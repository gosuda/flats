package wsconn

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// outcome is set once, with the result of one write.
type outcome struct {
	once sync.Once
	done chan struct{}
	err  error
}

func newOutcome() *outcome { return &outcome{done: make(chan struct{})} }

func (o *outcome) set(err error) { o.once.Do(func() { o.err = err; close(o.done) }) }

// serverSide is the server's end of the worker socket. settled is closed
// once the server closed it, or read from it after its close frame.
type serverSide struct {
	net.Conn
	closeSent atomic.Bool
	settled   *outcome
}

func (c *serverSide) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if len(b) > 0 && b[0] == 0x80|OpClose {
		c.closeSent.Store(true)
	}
	return n, err
}

func (c *serverSide) Read(b []byte) (int, error) {
	if c.closeSent.Load() {
		c.settled.set(nil)
	}
	return c.Conn.Read(b)
}

func (c *serverSide) Close() error {
	c.settled.set(nil)
	return c.Conn.Close()
}

// backendSide is the relay's end of the worker socket. It records the
// result of the relay's write of the visitor's first frame.
type backendSide struct {
	net.Conn
	wrote *outcome
}

func (c *backendSide) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if len(b) > 0 && b[0] == 0x80|OpText {
		c.wrote.set(err)
	}
	return n, err
}

// visitorSide is the relay's end of the visitor's connection. It holds the
// relay's write of a close frame until the relay's write of the visitor's
// frame has finished. When that write failed it waits until the relay
// closes this connection, and fails as a write on a closed connection does.
type visitorSide struct {
	net.Conn
	wrote  *outcome
	closed *outcome
}

func (c *visitorSide) Write(b []byte) (int, error) {
	if len(b) > 0 && b[0] == 0x80|OpClose {
		<-c.wrote.done
		if c.wrote.err != nil {
			<-c.closed.done
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Write(b)
}

func (c *visitorSide) Close() error {
	c.closed.set(nil)
	return c.Conn.Close()
}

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

// The server refuses a WebSocket with a close frame while the visitor's
// first frame is on its way, behind the relay the host uses for workers
// (httputil.ReverseProxy over a Unix socket). The relay ends on its first
// failed write, so a server that closes its socket right after the close
// frame makes the relay drop that frame. The order is fixed: the visitor
// sends only after the server closed its socket or reads after its close
// frame, and the relay forwards the close frame only after its write to
// the server has finished. Neither side of the relay offers CloseWrite
// here, as on a private route and on Windows; the runtime's
// TestCloseFrameSurvivesTheWorkerProxy runs the host's own proxy with and
// without it.
func TestCloseFrameSurvivesTheRelay(t *testing.T) {
	dir, err := os.MkdirTemp("", "wsr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "w")
	workerLn, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no Unix socket: %v", err)
	}
	settled, wrote, closed := newOutcome(), newOutcome(), newOutcome()
	servers := make(chan *Conn, 1)
	received := make(chan string, 4)
	worker := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := Upgrade(w, r, Options{})
		if err != nil {
			t.Error(err)
			return
		}
		go func() {
			for {
				m, err := ws.ReadMessage(1 << 20)
				if err != nil {
					return
				}
				received <- m
			}
		}()
		ws.Close(1008, "cross-origin connection")
		servers <- ws
	})}
	go worker.Serve(wrapListener{workerLn, func(c net.Conn) net.Conn { return &serverSide{Conn: c, settled: settled} }})
	t.Cleanup(func() { worker.Close() })

	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
		if err != nil {
			return nil, err
		}
		return &backendSide{Conn: c, wrote: wrote}, nil
	}}
	t.Cleanup(tr.CloseIdleConnections)
	relay := &http.Server{Handler: &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "flat", pr.In.Host
		},
		Transport:     tr,
		FlushInterval: -1,
	}}
	relayLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go relay.Serve(wrapListener{relayLn, func(c net.Conn) net.Conn { return &visitorSide{Conn: c, wrote: wrote, closed: closed} }})
	t.Cleanup(func() { relay.Close() })

	c, err := net.Dial("tcp", relayLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: flat\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, nil)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", res, err)
	}
	select {
	case <-settled.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the server neither closed its socket nor read after its close frame")
	}
	msg := []byte("hello")
	if _, err := c.Write(append([]byte{0x80 | OpText, 0x80 | byte(len(msg)), 0, 0, 0, 0}, msg...)); err != nil {
		t.Fatal(err)
	}
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		t.Fatalf("the visitor lost the close frame: %v (relay write to the server: %v)", err, wrote.err)
	}
	p := make([]byte, h[1]&0x7F)
	if _, err := io.ReadFull(br, p); err != nil || h[0] != 0x80|OpClose || len(p) < 2 {
		t.Fatalf("frame %x %q: %v", h, p, err)
	}
	if code, reason := binary.BigEndian.Uint16(p), string(p[2:]); code != 1008 || reason != "cross-origin connection" {
		t.Fatalf("close %d %q", code, reason)
	}
	c.Close()
	var ws *Conn
	select {
	case ws = <-servers:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler did not return")
	}
	select {
	case <-ws.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the server kept its socket after the visitor left")
	}
	select {
	case m := <-received:
		t.Fatalf("the server's owner read %q after Close", m)
	default:
	}
}
