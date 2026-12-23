package sheet

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// rawLive sends a handshake for the sheet's socket on route ("private" or
// "public") with the given version and returns the connection and the
// response. After a 101 it sends one masked text frame, msg, unless msg is
// empty, and then nothing: it reads nothing and answers no ping.
func rawLive(t *testing.T, s *site, route, version, msg string) (net.Conn, *http.Response) {
	t.Helper()
	host := strings.TrimPrefix(s.server.URL, "http://")
	c, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(c, "GET /%s/_sheet/ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: %s\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", route, host, version)
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode == http.StatusSwitchingProtocols && msg != "" {
		c.Write(append([]byte{0x81, 0x80 | byte(len(msg)), 0, 0, 0, 0}, msg...))
	}
	return c, res
}

// closeSlotSheet starts a sheet whose sockets have a minute of close grace
// and a gauge of their own. returned receives a value each time a request
// handler of the sheet has returned.
func closeSlotSheet(t *testing.T) (e *env, s *site, gauge *atomic.Int64, returned chan struct{}) {
	e = start(t)
	gauge = new(atomic.Int64)
	e.in.hub.closeGrace, e.in.hub.gauge = time.Minute, gauge
	returned = make(chan struct{}, 8)
	s = serve(e, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
			returned <- struct{}{}
		})
	})
	return e, s, gauge, returned
}

// waitPlaces polls the hub until it holds private and public places, one
// registered socket for each, and gauge reads as many.
func waitPlaces(t *testing.T, h *hub, gauge *atomic.Int64, private, public int, what string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		p, q, n := h.private, h.public, len(h.sockets)
		h.mu.Unlock()
		g := gauge.Load()
		if p == private && q == public && n == private+public && g == int64(n) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: private %d, public %d, sockets %d, gauge %d; want private %d and public %d",
				what, p, q, n, g, private, public)
		}
	}
}

// A socket keeps its Private or Public place, and its share of the
// connection gauge, until its close has ended, not only until its handler
// returned. A page that sent a bad hello and reads nothing keeps its place
// while the sheet waits for its close frame. The socket has a minute of
// grace, so only the page's end of stream, a Public withdrawal for a
// Public socket, or a stop for a Public socket ends the wait. Closing
// sockets count toward the limits, and a withdrawal or a stop also aborts
// a Public socket that still waits for its hello.
func TestAClosingSocketKeepsItsSheetSlot(t *testing.T) {
	for _, route := range []string{"private", "public"} {
		t.Run(route, func(t *testing.T) {
			e, s, gauge, returned := closeSlotSheet(t)
			c, res := rawLive(t, s, route, "13", "{}") // a bad hello: the sheet closes it
			if res.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("upgrade: %d", res.StatusCode)
			}
			within(t, "the return of the handler", returned)
			h := e.in.hub
			h.mu.Lock()
			private, public, sockets := h.private, h.public, len(h.sockets)
			h.mu.Unlock()
			want := [2]int{1, 0}
			if route == "public" {
				want = [2]int{0, 1}
			}
			if [2]int{private, public} != want || sockets != 1 || gauge.Load() != 1 {
				t.Fatalf("a closing socket: private %d, public %d, sockets %d, gauge %d; want %v, 1 socket and gauge 1",
					private, public, sockets, gauge.Load(), want)
			}
			c.Close() // the wait ends at the page's end of stream
			waitPlaces(t, h, gauge, 0, 0, "the place stayed taken after the close ended")
		})
	}
	for _, end := range []struct {
		name string
		do   func(in *Instance)
	}{
		{"a withdrawal", func(in *Instance) { in.WithdrawPublic() }},
		{"a stop", func(in *Instance) { in.Shutdown("deleted") }},
	} {
		t.Run(end.name+" aborts a closing Public socket", func(t *testing.T) {
			e, s, gauge, returned := closeSlotSheet(t)
			for _, route := range []string{"private", "public"} {
				if _, res := rawLive(t, s, route, "13", "{}"); res.StatusCode != http.StatusSwitchingProtocols {
					t.Fatalf("%s upgrade: %d", route, res.StatusCode)
				}
				within(t, "the return of the "+route+" handler", returned)
			}
			end.do(e.in)
			// The Private socket goes on waiting for the page.
			waitPlaces(t, e.in.hub, gauge, 1, 0, "the closing Public socket was not aborted")
		})
		// A Public socket that waits for its hello is in no list of
		// connections yet, and its close has not begun. Only the withdrawal
		// half guards the registry of sockets. The stop half passes without
		// it: Instance.ServeHTTP ties the request's context to the
		// instance's, so a stop also runs stopRoute, which aborts the socket.
		t.Run(end.name+" aborts a Public socket that waits for its hello", func(t *testing.T) {
			e, s, gauge, _ := closeSlotSheet(t)
			c, res := rawLive(t, s, "public", "13", "")
			if res.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("upgrade: %d", res.StatusCode)
			}
			h := e.in.hub
			// The handler registers the socket after the upgrade and then
			// waits for the hello.
			waitPlaces(t, h, gauge, 0, 1, "the socket was not registered")
			end.do(e.in)
			if n, err := c.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("the page read %d bytes and %v; want the end of the connection", n, err)
			}
			waitPlaces(t, h, gauge, 0, 0, "the place stayed taken after the abort")
		})
	}
	t.Run("closing sockets fill the Private limit", func(t *testing.T) {
		e, s, gauge, returned := closeSlotSheet(t)
		h := e.in.hub
		peers := make([]net.Conn, 0, maxPrivateConns)
		for i := range maxPrivateConns {
			c, res := rawLive(t, s, "private", "13", "{}")
			if res.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("upgrade %d: %d", i+1, res.StatusCode)
			}
			within(t, "the return of the handler", returned)
			peers = append(peers, c)
		}
		refusal := httptest.NewRecorder()
		writeError(refusal, unavailable("connections"))
		_, res := rawLive(t, s, "private", "13", "{}")
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != refusal.Code || string(body) != refusal.Body.String() {
			t.Fatalf("upgrade %d: %d %q (%v); want %d %q", maxPrivateConns+1, res.StatusCode, body, err, refusal.Code, refusal.Body)
		}
		if n, g := h.count(), gauge.Load(); n != maxPrivateConns || g != maxPrivateConns {
			t.Fatalf("closing sockets: count %d, gauge %d; want %d", n, g, maxPrivateConns)
		}
		for _, c := range peers {
			c.Close()
		}
		waitPlaces(t, h, gauge, 0, 0, "the places stayed taken after the closes ended")
		if _, res := rawLive(t, s, "private", "13", "{}"); res.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade after the closes: %d", res.StatusCode)
		}
	})
	t.Run("a failed handshake", func(t *testing.T) {
		e, s, gauge, _ := closeSlotSheet(t)
		for range 2 {
			if _, res := rawLive(t, s, "public", "12", ""); res.StatusCode != http.StatusBadRequest {
				t.Fatalf("handshake with version 12: %d, want 400", res.StatusCode)
			}
		}
		h := e.in.hub
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.public != 0 || len(h.sockets) != 0 || gauge.Load() != 0 {
			t.Fatalf("failed handshakes kept places: public %d, sockets %d, gauge %d", h.public, len(h.sockets), gauge.Load())
		}
	})
}
