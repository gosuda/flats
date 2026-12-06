package runtime

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/wsconn"
)

// After ws.close() the flat gets no message for frames that arrive later,
// its close callback reports the code and reason it sent, and the slot is
// held until the connection is closed.
func TestWsCloseDropsLaterMessagesAndKeepsItsCode(t *testing.T) {
	h := &wsHub{conns: make(map[int64]*wsconn.Conn), events: make(chan wsEvent, 8), stop: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.serve(w, r, r.URL.String(), nil)
	}))
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	client, err := wsconn.Dial(t.Context(), func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}, address, "/ws")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(1006, "")
	var id int64
	select {
	case ev := <-h.events:
		if ev.Type != "open" {
			t.Fatalf("first event %q", ev.Type)
		}
		id = ev.ID
	case <-time.After(10 * time.Second):
		t.Fatal("no open event")
	}
	h.close(id, 1008, "cross-origin connection")
	if err := client.WriteFrame(wsconn.OpText, []byte("late")); err != nil {
		t.Fatal(err)
	}
	_, err = client.ReadMessage(MaxWSMessage)
	if ce, ok := errors.AsType[*wsconn.CloseError](err); !ok || ce.Code != 1008 || ce.Reason != "cross-origin connection" {
		t.Fatalf("client read %v", err)
	}
	select {
	case ev := <-h.events:
		if ev.Type != "close" || ev.Code != 1008 || ev.Reason != "cross-origin connection" {
			t.Fatalf("event after close(): %q %d %q", ev.Type, ev.Code, ev.Reason)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no close event")
	}
	waitNoSlots(t, h)
}

func waitNoSlots(t *testing.T, h *wsHub) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		active := h.active
		h.mu.Unlock()
		if active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the slot stayed charged after the client left")
		}
	}
}

// once is a signal set at most once.
type once struct {
	o    sync.Once
	done chan struct{}
}

func newOnce() *once { return &once{done: make(chan struct{})} }
func (s *once) set() { s.o.Do(func() { close(s.done) }) }
func (s *once) is() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// workerSide is the worker's end of its socket. settled is set once the
// worker closed it or read from it after its close frame; arrived once a
// read after the close frame returned bytes.
type workerSide struct {
	net.Conn
	closeSent        atomic.Bool
	settled, arrived *once
}

func (c *workerSide) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if len(b) > 0 && b[0] == 0x80|wsconn.OpClose {
		c.closeSent.Store(true)
	}
	return n, err
}

func (c *workerSide) Read(b []byte) (int, error) {
	after := c.closeSent.Load()
	if after {
		c.settled.set()
	}
	n, err := c.Conn.Read(b)
	if after && n > 0 {
		c.arrived.set()
	}
	return n, err
}

func (c *workerSide) Close() error {
	c.settled.set()
	return c.Conn.Close()
}

// visitorSide is the proxy's end of the visitor's connection. It holds the
// proxy's write of a close frame until the worker has read the visitor's
// frame, or until the proxy closes this connection; then the write fails,
// as a write on a closed connection does.
type visitorSide struct {
	net.Conn
	arrived, closed *once
}

func (c *visitorSide) Write(b []byte) (int, error) {
	if len(b) > 0 && b[0] == 0x80|wsconn.OpClose {
		select {
		case <-c.arrived.done:
		case <-c.closed.done:
		}
		if !c.arrived.is() {
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Write(b)
}

func (c *visitorSide) Close() error {
	c.closed.set()
	return c.Conn.Close()
}

// visitorSideCW also offers CloseWrite, as a TCP connection on a Public
// route does, so the proxy half-closes toward the visitor.
type visitorSideCW struct{ *visitorSide }

func (c visitorSideCW) CloseWrite() error { return c.Conn.(*net.TCPConn).CloseWrite() }

type wrapListener struct {
	net.Listener
	wrap func(net.Conn) net.Conn
}

func (l wrapListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return l.wrap(c), nil
}

// The flat refuses a socket with ws.close(1008) while the visitor's first
// frame is on its way, behind the host's own proxy to the worker
// (instance.connect, with the platform's workerConn). The order is fixed:
// the visitor sends after the worker closed its socket or reads after its
// close frame, and the proxy forwards the close frame only after the worker
// read the visitor's frame or the proxy closed the visitor's connection.
func TestCloseFrameSurvivesTheWorkerProxy(t *testing.T) {
	for _, cw := range []bool{false, true} {
		t.Run(fmt.Sprintf("visitor CloseWrite %t", cw), func(t *testing.T) {
			dir, err := os.MkdirTemp("", "wsp")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			sock := filepath.Join(dir, "w")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Skipf("no Unix socket: %v", err)
			}
			settled, arrived, visitorClosed := newOnce(), newOnce(), newOnce()
			h := &wsHub{conns: make(map[int64]*wsconn.Conn), events: make(chan wsEvent, 8), stop: make(chan struct{})}
			worker := newWorkerServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.serve(w, r, r.URL.String(), nil)
			}))
			go worker.Serve(wrapListener{ln, func(c net.Conn) net.Conn { return &workerSide{Conn: c, settled: settled, arrived: arrived} }})
			t.Cleanup(func() { worker.Close() })
			in := &instance{sock: sock}
			in.spec.Log = func(level, msg string) { t.Logf("%s: %s", level, msg) }
			in.connect()
			t.Cleanup(in.tr.CloseIdleConnections)
			rl, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			proxy := &http.Server{Handler: in.proxy}
			go proxy.Serve(wrapListener{rl, func(c net.Conn) net.Conn {
				v := &visitorSide{Conn: c, arrived: arrived, closed: visitorClosed}
				if cw {
					return visitorSideCW{v}
				}
				return v
			}})
			t.Cleanup(func() { proxy.Close() })

			c, err := net.Dial("tcp", rl.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			fmt.Fprintf(c, "GET /_docs/ws HTTP/1.1\r\nHost: notes\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
			br := bufio.NewReader(c)
			res, err := http.ReadResponse(br, nil)
			if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("upgrade: %v %v", res, err)
			}
			var ev wsEvent
			select {
			case ev = <-h.events:
			case <-time.After(10 * time.Second):
				t.Fatal("no open event")
			}
			h.close(ev.ID, 1008, "cross-origin connection") // the flat's open() refuses
			select {
			case <-settled.done:
			case <-time.After(10 * time.Second):
				t.Fatal("the worker neither closed its socket nor read after its close frame")
			}
			msg := []byte(`{"t":"hello"}`)
			if _, err := c.Write(append([]byte{0x81, 0x80 | byte(len(msg)), 0, 0, 0, 0}, msg...)); err != nil {
				t.Fatal(err)
			}
			var hd [2]byte
			if _, err := io.ReadFull(br, hd[:]); err != nil {
				t.Fatalf("the visitor lost the close frame: %v", err)
			}
			p := make([]byte, hd[1]&0x7F)
			if _, err := io.ReadFull(br, p); err != nil || hd[0] != 0x80|wsconn.OpClose || len(p) < 2 {
				t.Fatalf("frame %x %q: %v", hd, p, err)
			}
			if code, reason := binary.BigEndian.Uint16(p), string(p[2:]); code != 1008 || reason != "cross-origin connection" {
				t.Fatalf("close %d %q", code, reason)
			}
			c.Close()
			waitNoSlots(t, h)
		})
	}
}

// At the JS level: message() still runs for a message the host received
// before the flat called ws.close(), with readyState 2, and does not run
// for a frame that arrives after it; the close callback gets the code the
// flat sent.
func TestJSMessagesAroundClose(t *testing.T) {
	start := time.Now()
	phase := func(name string) { t.Logf("phase %s at %v", name, time.Since(start).Round(time.Millisecond)) }
	t.Cleanup(func() { phase("cleanup done") })
	f := mustStart(t, newManager(t), "ws-close", map[string]string{"index.js": `
export default { websocket: {
  message(ws, data, env) {
    console.log("message " + data + " readyState " + ws.readyState);
    if (data === "hold") { while (env.FILES.get("go") === null) {} return; }
    if (data === "close") ws.close(4000, "bye");
  },
  close(ws) { console.log("close " + ws.closeCode + " " + ws.closeReason); },
}};`}, "index.js", nil)
	phase("started")
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", addr)
	br := bufio.NewReader(c)
	if res, err := http.ReadResponse(br, nil); err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v; logs:\n%s", res, err, f.logs)
	}
	frame := func(op byte, payload string) []byte {
		return append([]byte{0x80 | op, 0x80 | byte(len(payload)), 0, 0, 0, 0}, payload...)
	}
	readFrame := func() (byte, string) {
		t.Helper()
		var hd [2]byte
		if _, err := io.ReadFull(br, hd[:]); err != nil {
			t.Fatalf("read: %v; logs:\n%s", err, f.logs)
		}
		p := make([]byte, hd[1]&0x7F)
		if _, err := io.ReadFull(br, p); err != nil {
			t.Fatal(err)
		}
		return hd[0] & 0x0F, string(p)
	}
	c.Write(frame(wsconn.OpText, "hold"))
	f.logs.waitFor(t, "message hold readyState 1") // the WebSocket VM is busy
	phase("holding")
	// The host reads both messages and the ping; the pong shows that it read
	// them, so both wait in the event queue behind "hold".
	c.Write(append(append(frame(wsconn.OpText, "close"), frame(wsconn.OpText, "queued")...), frame(wsconn.OpPing, "p")...))
	if op, p := readFrame(); op != wsconn.OpPong || p != "p" {
		t.Fatalf("frame %d %q", op, p)
	}
	if err := os.MkdirAll(filepath.Join(f.dataDir, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dataDir, "files", "go"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if op, p := readFrame(); op != wsconn.OpClose || binary.BigEndian.Uint16([]byte(p)) != 4000 || p[2:] != "bye" {
		t.Fatalf("frame %d %q", op, p)
	}
	c.Write(frame(wsconn.OpText, "late"))
	c.Write(frame(wsconn.OpClose, "\x0f\xa0"))
	f.logs.waitFor(t, "close 4000 bye")
	phase("closed")
	if !f.logs.find("message queued readyState 2") {
		t.Fatalf("the message received before close() did not reach message(); logs:\n%s", f.logs)
	}
	if f.logs.find("message late") {
		t.Fatalf("a frame sent after close() reached message(); logs:\n%s", f.logs)
	}
}

// rawVisitor upgrades a raw TCP client to the hub's server and returns it
// with its reader; it then sends nothing unless the test does.
func rawVisitor(t *testing.T, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", addr)
	br := bufio.NewReader(c)
	if res, err := http.ReadResponse(br, nil); err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", res, err)
	}
	return c, br
}

// The hub's shutdown ends every socket's wait at its deadline, also for a
// socket whose reader saw the stop first and closed it with "going away"
// and no deadline: a reader waiting in post on a full event queue, or a
// Public reader waiting in pace. The sockets have a minute of grace, so
// only the deadline can end the waits; the visitors answer nothing.
func TestHubShutdownEndsAtTheStopDeadline(t *testing.T) {
	cases := []struct {
		name    string
		public  bool
		queue   int // capacity of the event queue nobody reads
		clients int
		first   int // readers that must close their socket before the hub does
	}{
		{"silent sockets", false, 8, 3, 0},
		{"readers waiting in post", false, 2, 5, 3},
		{"Public readers waiting in pace", true, 0, 4, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The stopping hook reads conns, which the test fills before it
			// starts shutdown; the hooks themselves are set before any reader
			// runs, since post reads them.
			var conns []*wsconn.Conn
			stopping := func() {
				for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
					first := 0
					for _, c := range conns {
						if code, why := c.CloseStatus(); code == 1001 && why == "going away" {
							first++
						}
					}
					if first >= tc.first {
						return
					}
					if time.Now().After(deadline) {
						t.Errorf("%d readers closed their sockets first, want %d", first, tc.first)
						return
					}
				}
			}
			h := &wsHub{conns: make(map[int64]*wsconn.Conn), events: make(chan wsEvent, tc.queue), stop: make(chan struct{}),
				closeGrace: time.Minute, hooks: &wsHooks{stopping: stopping}}
			if tc.public {
				h.enablePublicPools()
				h.publicFrames = newTokenBucket(1e-9, 1) // one message passes; the others wait in pace
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.serve(w, r, r.URL.String(), nil)
			}))
			defer server.Close()
			addr := strings.TrimPrefix(server.URL, "http://")
			var readers []*bufio.Reader
			for range tc.clients {
				c, br := rawVisitor(t, addr)
				if tc.public {
					c.Write([]byte{0x81, 0x80 | 2, 0, 0, 0, 0, 'h', 'i'})
				}
				readers = append(readers, br)
			}
			// Wait until every reader is where the case puts it.
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
				h.mu.Lock()
				n := len(h.conns)
				h.mu.Unlock()
				ready := n == tc.clients && len(h.events) == min(tc.queue, tc.clients)
				if tc.public { // every reader took its token: the first passed, the others wait
					h.publicFrames.mu.Lock()
					ready = n == tc.clients && h.publicFrames.tokens < 1.5-float64(tc.clients)
					h.publicFrames.mu.Unlock()
				}
				if ready {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the readers did not get into place")
				}
			}
			h.mu.Lock()
			conns = slices.Collect(maps.Values(h.conns))
			h.mu.Unlock()
			done := make(chan struct{})
			go func() { h.shutdown(time.Now()); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("shutdown waited past its deadline")
			}
			for _, br := range readers {
				var hd [2]byte
				for {
					if _, err := io.ReadFull(br, hd[:]); err != nil {
						t.Fatalf("visitor read: %v", err)
					}
					p := make([]byte, hd[1]&0x7F)
					if _, err := io.ReadFull(br, p); err != nil {
						t.Fatal(err)
					}
					if hd[0] == 0x80|wsconn.OpClose {
						if binary.BigEndian.Uint16(p) != 1001 {
							t.Fatalf("close frame %q", p)
						}
						break
					}
				}
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
				h.mu.Lock()
				active := h.active + h.publicActive
				h.mu.Unlock()
				if active == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the slots stayed charged")
				}
			}
		})
	}
}

// A worker that stops with silent WebSocket visitors and an HTTP request in
// flight exits by itself before the host's 3-second kill: the sockets' wait
// ends at the deadline that also ends the request drain. The visitors still
// read 1001. The margin is the worker's teardown after that deadline.
func TestWorkerStopWithSilentSocketsIsNotKilled(t *testing.T) {
	if raceEnabled {
		t.Skip("a -race worker's teardown is far slower than a real one; the margin under test is a real worker's")
	}
	f := mustStart(t, newManager(t), "ws-stop", map[string]string{"index.js": `
export default {
  fetch(req) {
    if (new URL(req.url).pathname === "/slow") {
      console.log("slow start");
      const end = Date.now() + 1300;
      while (Date.now() < end) {}
      return new Response("slow");
    }
    return new Response("ok");
  },
  websocket: { open(ws) {}, message(ws, data) {}, close(ws) {} },
};`}, "index.js", nil)
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	var readers []*bufio.Reader
	for range 2 {
		c, br := rawVisitor(t, addr)
		c.Write([]byte{0x89, 0x80, 0, 0, 0, 0}) // a ping answered shows the worker's reader runs
		var hd [2]byte
		if _, err := io.ReadFull(br, hd[:]); err != nil || hd[0] != 0x80|wsconn.OpPong {
			t.Fatalf("no pong: %x %v", hd, err)
		}
		readers = append(readers, br)
	}
	go f.srv.Client().Get(f.srv.URL + "/slow")
	f.logs.waitFor(t, "slow start")
	in := f.inst.(*instance)
	in.mu.Lock()
	p := in.p
	in.mu.Unlock()
	f.inst.Stop()
	<-p.done
	if p.err != nil {
		t.Fatalf("the worker did not exit by itself: %v", p.err)
	}
	for _, br := range readers {
		var hd [2]byte
		if _, err := io.ReadFull(br, hd[:]); err != nil {
			t.Fatalf("visitor read: %v", err)
		}
		pl := make([]byte, hd[1]&0x7F)
		io.ReadFull(br, pl)
		if hd[0] != 0x80|wsconn.OpClose || binary.BigEndian.Uint16(pl) != 1001 {
			t.Fatalf("frame %x %q, want close 1001", hd, pl)
		}
	}
}

// A worker that stops lets its HTTP requests finish before it closes its
// WebSockets (spec item 12): while a request is held, a visitor gets no
// close frame, and once the request finishes it gets 1001. The request is
// released well before the 2-second drain deadline, so the close frame
// cannot come earlier in a correct worker, however slow the host.
func TestWorkerClosesItsSocketsAfterTheHTTPDrain(t *testing.T) {
	f := mustStart(t, newManager(t), "ws-drain", map[string]string{"index.js": `
export default {
  fetch(req, env) {
    if (new URL(req.url).pathname === "/hold") {
      console.log("hold start");
      while (env.FILES.get("go") === null) {}
      return new Response("held");
    }
    return new Response("ok");
  },
  websocket: { open(ws) {}, message(ws, data) {}, close(ws) {} },
};`}, "index.js", nil)
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	c, br := rawVisitor(t, addr)
	c.Write([]byte{0x89, 0x80, 0, 0, 0, 0}) // a ping answered shows the worker's reader runs
	var hd [2]byte
	if _, err := io.ReadFull(br, hd[:]); err != nil || hd[0] != 0x80|wsconn.OpPong {
		t.Fatalf("no pong: %x %v", hd, err)
	}
	held := make(chan string, 1)
	go func() {
		res, err := f.srv.Client().Get(f.srv.URL + "/hold")
		if err != nil {
			held <- err.Error()
			return
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		held <- fmt.Sprintf("%d %s", res.StatusCode, body)
	}()
	f.logs.waitFor(t, "hold start")
	stopped := make(chan struct{})
	go func() { f.inst.Stop(); close(stopped) }()
	c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if _, err := io.ReadFull(br, hd[:]); err == nil {
		t.Fatalf("the visitor got frame %x while an HTTP request was still running", hd)
	} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("visitor read during the drain: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(f.dataDir, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dataDir, "files", "go"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(br, hd[:]); err != nil {
		t.Fatalf("visitor read after the request: %v", err)
	}
	p := make([]byte, hd[1]&0x7F)
	io.ReadFull(br, p)
	if hd[0] != 0x80|wsconn.OpClose || len(p) < 2 || binary.BigEndian.Uint16(p) != 1001 {
		t.Fatalf("frame %x %q, want close 1001", hd, p)
	}
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not stop")
	}
	t.Logf("the held request: %s", <-held)
}
