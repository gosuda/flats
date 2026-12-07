package wsconn

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// peerKey masks every frame the test peer sends, as a client must.
var peerKey = [4]byte{0x37, 0xFA, 0x21, 0x3D}

// peerFrameBytes is one masked frame as a client sends it.
func peerFrameBytes(fin bool, op byte, payload []byte) []byte {
	h := []byte{op}
	if fin {
		h[0] |= 0x80
	}
	switch l := len(payload); {
	case l < 126:
		h = append(h, 0x80|byte(l))
	case l <= 0xFFFF:
		h = append(h, 0x80|126, byte(l>>8), byte(l))
	default:
		h = binary.BigEndian.AppendUint64(append(h, 0x80|127), uint64(l))
	}
	h = append(h, peerKey[:]...)
	for i, c := range payload {
		h = append(h, c^peerKey[i&3])
	}
	return h
}

// peerFrame writes one final masked frame and fails unless the server reads
// it within 10 seconds.
func peerFrame(t *testing.T, c net.Conn, op byte, payload []byte) {
	t.Helper()
	peerRaw(t, c, peerFrameBytes(true, op, payload))
}

func peerRaw(t *testing.T, c net.Conn, b []byte) {
	t.Helper()
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write(b); err != nil {
		t.Fatalf("peer write: %v (the server stopped reading)", err)
	}
}

// closeAndPong reads the server's next two frames, a close frame and a pong
// in either order (both may go out first), and returns the pong's payload.
func closeAndPong(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	var pong string
	seen := map[byte]bool{}
	for range 2 {
		op, p := readServerFrame(t, br)
		seen[op] = true
		if op == OpPong {
			pong = string(p)
		}
	}
	if !seen[OpClose] || !seen[OpPong] {
		t.Fatalf("frames %v, want a close frame and a pong", seen)
	}
	return pong
}

// readServerFrame reads one unmasked frame from the server.
func readServerFrame(t *testing.T, br *bufio.Reader) (byte, []byte) {
	t.Helper()
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		t.Fatalf("peer read: %v", err)
	}
	p := make([]byte, h[1]&0x7F)
	if _, err := io.ReadFull(br, p); err != nil {
		t.Fatal(err)
	}
	return h[0] & 0x0F, p
}

// within fails unless ch is closed within 10 seconds.
func within(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

func waitDone(t *testing.T, ws *Conn) {
	t.Helper()
	select {
	case <-ws.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Close kept the connection after the peer answered")
	}
}

// watchConn watches the server's side of a connection. It counts reads,
// notes the past read deadline that Close sets, can hold the reader's
// first future deadline until that one is set, and can hold a read that
// ended with a timeout to see whether another read starts meanwhile.
type watchConn struct {
	net.Conn
	reading, starts atomic.Int32
	overlap         atomic.Bool
	kickOnce        sync.Once
	kicked          chan struct{}
	closeOnce       sync.Once
	closed          chan struct{}
	holdRearm       bool
	rearmOnce       sync.Once
	rearmed         chan struct{}
	holdTimedOut    time.Duration
}

func newWatchConn(c net.Conn) *watchConn {
	return &watchConn{Conn: c, kicked: make(chan struct{}), closed: make(chan struct{}), rearmed: make(chan struct{})}
}

func (c *watchConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (c *watchConn) Read(b []byte) (int, error) {
	if c.reading.Add(1) > 1 {
		c.overlap.Store(true)
	}
	c.starts.Add(1)
	n, err := c.Conn.Read(b)
	var ne net.Error
	if c.holdTimedOut > 0 && errors.As(err, &ne) && ne.Timeout() {
		before := c.starts.Load()
		for deadline := time.Now().Add(c.holdTimedOut); time.Now().Before(deadline) && c.starts.Load() == before; {
			time.Sleep(time.Millisecond)
		}
	}
	c.reading.Add(-1)
	return n, err
}

func (c *watchConn) SetReadDeadline(t time.Time) error {
	switch {
	case !t.IsZero() && !t.After(time.Now()):
		err := c.Conn.SetReadDeadline(t)
		c.kickOnce.Do(func() { close(c.kicked) })
		return err
	case !t.IsZero() && c.holdRearm:
		held := false
		c.rearmOnce.Do(func() { held = true })
		if held {
			close(c.rearmed)
			select { // the reader's deadline comes after Close's
			case <-c.kicked:
			case <-c.closed:
			case <-time.After(10 * time.Second):
			}
		}
	}
	return c.Conn.SetReadDeadline(t)
}

// waitReading returns once the server has started a read after the first
// `after` reads and is blocked in it.
func waitReading(t *testing.T, c *watchConn, after int32) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); c.starts.Load() <= after || c.reading.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the server's reader never blocked in a read")
		}
	}
}

// pipeServer is a server Conn on one end of net.Pipe, with a minute of
// grace so that an early end of Close is not the timer, and a peer whose
// reads fail after 10 seconds.
func pipeServer(t *testing.T) (*Conn, *watchConn, net.Conn, *bufio.Reader) {
	t.Helper()
	pa, b := net.Pipe()
	a := newWatchConn(pa)
	t.Cleanup(func() { a.Close(); b.Close() })
	b.SetReadDeadline(time.Now().Add(10 * time.Second))
	server := newConn(a, bufio.NewReader(a), false)
	server.grace = time.Minute
	go server.writer()
	return server, a, b, bufio.NewReader(b)
}

// readAsync runs one ReadMessage and returns its result.
func readAsync(server *Conn, max int) <-chan error {
	read := make(chan error, 1)
	go func() {
		m, err := server.ReadMessage(max)
		if err == nil {
			err = errors.New("read " + strconv.Quote(m))
		}
		read <- err
	}()
	return read
}

func wantErrClosed(t *testing.T, read <-chan error) {
	t.Helper()
	select {
	case err := <-read:
		if !errors.Is(err, errClosed) {
			t.Fatalf("read in progress: %v, want errClosed", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a read in progress waited for the peer")
	}
}

// After its close frame the server keeps reading until the peer's close
// frame or the end of its stream: data frames of every length encoding are
// discarded, pings are answered with the unmasked payload, and the
// connection then closes at once, long before the grace.
func TestCloseWaitsForThePeer(t *testing.T) {
	echo := func(t *testing.T, p net.Conn, _ *bufio.Reader) { peerFrame(t, p, OpClose, []byte{0x03, 0xE8}) }
	cases := []struct {
		name string
		peer func(t *testing.T, p net.Conn, br *bufio.Reader)
	}{
		{"close frame", echo},
		{"end of stream", func(t *testing.T, p net.Conn, _ *bufio.Reader) { p.Close() }},
		{"data of each length, then close frame", func(t *testing.T, p net.Conn, br *bufio.Reader) {
			peerFrame(t, p, OpText, []byte("late"))        // 7-bit length
			peerFrame(t, p, OpText, make([]byte, 300))     // 16-bit length
			peerFrame(t, p, OpBinary, make([]byte, 70000)) // 64-bit length
			echo(t, p, br)
		}},
		{"pong and data, then close frame", func(t *testing.T, p net.Conn, br *bufio.Reader) {
			peerFrame(t, p, OpPong, []byte("unasked"))
			peerFrame(t, p, OpText, []byte("still read")) // fails if the pong ended the wait
			echo(t, p, br)
		}},
		{"ping, then close frame", func(t *testing.T, p net.Conn, br *bufio.Reader) {
			peerFrame(t, p, OpPing, []byte("are you there"))
			if op, payload := readServerFrame(t, br); op != OpPong || string(payload) != "are you there" {
				t.Fatalf("answer to a ping: op %d %q", op, payload)
			}
			echo(t, p, br)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, a, b, br := pipeServer(t)
			read := readAsync(server, 1<<20)
			waitReading(t, a, 0) // Close finds the owner's read blocked
			server.Close(1000, "bye")
			if op, p := readServerFrame(t, br); op != OpClose || string(p[2:]) != "bye" {
				t.Fatalf("first frame: op %d %q", op, p)
			}
			// The owner's read ends with the close frame, whatever the peer does.
			wantErrClosed(t, read)
			tc.peer(t, b, br)
			waitDone(t, server)
			if n, err := br.Read(make([]byte, 1)); n != 0 || err == nil {
				t.Fatalf("after Done the peer read %d bytes, %v", n, err)
			}
			if _, err := server.ReadMessage(1 << 20); !errors.Is(err, errClosed) {
				t.Fatalf("read after Close: %v", err)
			}
		})
	}
}

// A data frame that arrives after Close, before the close frame is out, is
// not returned to the owner, also when it is a fragment or larger than the
// owner's limit. Such a frame is discarded, not refused, so the wait still
// reads frames and answers a ping.
func TestNoDataReachesTheOwnerAfterClose(t *testing.T) {
	cases := []struct {
		name          string
		before, after [][]byte // sent before and after the peer reads the close frame
	}{
		{"one frame", [][]byte{peerFrameBytes(true, OpText, []byte("after close"))}, nil},
		{"fragments", [][]byte{peerFrameBytes(false, OpText, []byte("after"))}, [][]byte{peerFrameBytes(true, OpCont, []byte(" close"))}},
		{"over the limit", [][]byte{peerFrameBytes(true, OpText, make([]byte, 2000))}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, a, b, br := pipeServer(t)
			read := readAsync(server, 1000)
			waitReading(t, a, 0)
			// The close frame waits for the peer to read it, so these frames
			// reach the owner's read before Close's deadline does.
			server.Close(1000, "bye")
			for _, f := range tc.before {
				peerRaw(t, b, f)
			}
			wantErrClosed(t, read)
			readServerFrame(t, br)
			for _, f := range tc.after {
				peerRaw(t, b, f)
			}
			peerFrame(t, b, OpPing, []byte("p"))
			if op, p := readServerFrame(t, br); op != OpPong || string(p) != "p" {
				t.Fatalf("answer to a ping: op %d %q", op, p)
			}
			peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
			waitDone(t, server)
		})
	}
}

// Close's past deadline can land just before the reader re-arms its idle
// deadline. The reader then sees Close and returns instead of waiting for
// the idle timeout.
func TestCloseBeforeTheReaderRearms(t *testing.T) {
	pa, b := net.Pipe()
	a := newWatchConn(pa)
	a.holdRearm = true
	defer a.Close()
	defer b.Close()
	b.SetReadDeadline(time.Now().Add(10 * time.Second))
	server := newConn(a, bufio.NewReader(a), false)
	server.readIdleTimeout, server.grace = time.Minute, time.Minute
	go server.writer()
	read := readAsync(server, 1<<20)
	within(t, a.rearmed, "the reader did not re-arm its deadline") // its deadline will come after Close's
	server.Close(1000, "bye")
	br := bufio.NewReader(b)
	readServerFrame(t, br)
	wantErrClosed(t, read)
	peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
	waitDone(t, server)
}

// Close's wait never reads while the owner's read is still in progress.
func TestCloseKeepsOneReader(t *testing.T) {
	server, a, b, br := pipeServer(t)
	a.holdTimedOut = time.Second // a second reader would start meanwhile
	read := readAsync(server, 1<<20)
	waitReading(t, a, 0)
	server.Close(1000, "bye")
	readServerFrame(t, br)
	wantErrClosed(t, read)
	peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
	waitDone(t, server)
	if a.overlap.Load() {
		t.Fatal("two reads ran at once")
	}
}

// Close's deadline cuts a frame the owner is reading, at each place a cut
// can land, while the peer stalls. The owner's read returns at once; the
// wait then finishes the frame from where the owner's read stopped, so it
// still answers a ping (with the whole unmasked payload when the cut frame
// is the ping) and ends at the peer's close frame (also when that is the
// cut frame).
func TestCloseInsideAFrame(t *testing.T) {
	text := peerFrameBytes(true, OpText, []byte("0123456789"))
	cases := []struct {
		name  string
		frame []byte
		cut   int  // bytes sent before Close
		ping  bool // the cut frame is a ping "are you there"
		close bool // the cut frame is the peer's close frame
	}{
		{"in the header", text, 1, false, false},
		{"in the extended length", peerFrameBytes(true, OpText, make([]byte, 300)), 3, false, false},
		{"in the mask key", text, 4, false, false},
		{"in the payload", text, 9, false, false},
		{"in the mask key after a 64-bit length", peerFrameBytes(true, OpBinary, make([]byte, 70000)), 12, false, false},
		{"in the payload after a 64-bit length", peerFrameBytes(true, OpBinary, make([]byte, 70000)), 114, false, false},
		{"in a ping's payload", peerFrameBytes(true, OpPing, []byte("are you there")), 11, true, false},
		{"in a close frame's payload", peerFrameBytes(true, OpClose, []byte{0x03, 0xE8, 'o', 'k'}), 7, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, a, b, br := pipeServer(t)
			read := readAsync(server, 1<<20)
			waitReading(t, a, 0)
			n := a.starts.Load()
			peerRaw(t, b, tc.frame[:tc.cut])
			waitReading(t, a, n) // the reader waits for the rest of the frame
			server.Close(1000, "bye")
			readServerFrame(t, br)
			within(t, a.kicked, "Close set no deadline to end the read")
			wantErrClosed(t, read) // the peer is still stalled inside the frame
			peerRaw(t, b, tc.frame[tc.cut:])
			switch {
			case tc.close:
			case tc.ping:
				if op, p := readServerFrame(t, br); op != OpPong || string(p) != "are you there" {
					t.Fatalf("answer to the cut ping: op %d %q", op, p)
				}
				peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
			default:
				peerFrame(t, b, OpPing, []byte("p"))
				if op, p := readServerFrame(t, br); op != OpPong || string(p) != "p" {
					t.Fatalf("answer to a ping: op %d %q", op, p)
				}
				peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
			}
			waitDone(t, server)
		})
	}
}

// A ReadMessage called after Close returns at once, also while the wait
// holds the read lock because the peer has not answered.
func TestReadAfterCloseReturnsAtOnce(t *testing.T) {
	server, a, _, br := pipeServer(t)
	read := readAsync(server, 1<<20)
	waitReading(t, a, 0)
	n := a.starts.Load()
	server.Close(1000, "bye")
	readServerFrame(t, br)
	wantErrClosed(t, read)
	waitReading(t, a, n) // the wait reads; the peer answers nothing
	wantErrClosed(t, readAsync(server, 1<<20))
}

// A close frame that cannot be written within the write timeout ends the
// close at once: there is no wait for a peer that does not read, though the
// socket is still open and the grace is long.
func TestCloseEndsWhenTheCloseFrameCannotBeWritten(t *testing.T) {
	server, _, _, _ := pipeServer(t) // the peer never reads; the grace is a minute
	server.writeTimeout = 100 * time.Millisecond
	server.Close(1000, "bye")
	waitDone(t, server)
}

// A peer that answers nothing keeps the connection for the grace only. The
// TCP pair takes the close frame into its buffer, so the timer does not
// race the peer's read.
func TestCloseEndsAtTheGrace(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peer, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	server := newConn(c, bufio.NewReader(c), false)
	server.grace = 100 * time.Millisecond
	go server.writer()
	server.Close(1001, "going away")
	waitDone(t, server)
	peer.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(peer)
	if op, p := readServerFrame(t, br); op != OpClose || string(p[2:]) != "going away" {
		t.Fatalf("frame: op %d %q", op, p)
	}
	if _, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("after the close frame: %v, want EOF", err)
	}
}

// After a read failure the stream position is lost: the server discards
// bytes until the peer ends its stream and does not take a close frame
// from the peer as the end (RFC 6455 section 7.1.7).
func TestCloseAfterABrokenReadDrainsUntilEnd(t *testing.T) {
	server, _, b, br := pipeServer(t)
	go b.Write([]byte{0x81, 0x00}) // unmasked: a protocol error
	_, err := server.ReadMessage(1 << 20)
	var ce *CloseError
	if !errors.As(err, &ce) || ce.Code != 1002 {
		t.Fatalf("read: %v", err)
	}
	server.Close(1002, ce.Reason)
	readServerFrame(t, br)
	peerFrame(t, b, OpClose, []byte{0x03, 0xEA})
	peerFrame(t, b, OpText, []byte("still read")) // fails if the server stopped reading
	b.Close()
	waitDone(t, server)
}

// When the peer started the closing handshake, the server closes the
// connection right after its answer (RFC 6455 section 5.5.1), although
// the peer waits for that.
func TestCloseAnsweringThePeerEndsAtOnce(t *testing.T) {
	server, _, b, br := pipeServer(t)
	go b.Write(peerFrameBytes(true, OpClose, []byte{0x0F, 0xA0, 'o', 'k'}))
	_, err := server.ReadMessage(1 << 20)
	var ce *CloseError
	if !errors.As(err, &ce) || ce.Code != 4000 {
		t.Fatalf("read: %v", err)
	}
	server.Close(ce.Code, "")
	if op, p := readServerFrame(t, br); op != OpClose || binary.BigEndian.Uint16(p) != 4000 {
		t.Fatalf("answer: op %d %q", op, p)
	}
	waitDone(t, server)
}

// Send and Close race. Every message whose Send returned nil reaches the
// peer before the close frame, in order; every Send after Close returns an
// error and sends nothing.
func TestSendRacingClose(t *testing.T) {
	for range 20 {
		server, _, b, br := pipeServer(t)
		got := make(chan []string, 1)
		go func() {
			var texts []string
			for {
				var h [2]byte
				if _, err := io.ReadFull(br, h[:]); err != nil {
					got <- append(texts, "read failed: "+err.Error())
					return
				}
				p := make([]byte, h[1]&0x7F)
				if _, err := io.ReadFull(br, p); err != nil || h[0]&0x0F == OpClose {
					got <- texts
					return
				}
				texts = append(texts, string(p))
			}
		}()
		var accepted []string
		refused := false
		closed := make(chan struct{})
		for n := range 200 {
			if n == 20 {
				go func() { server.Close(1000, "bye"); close(closed) }()
			}
			if err := server.Send(strconv.Itoa(n)); err != nil {
				refused = true
				continue
			}
			if refused {
				t.Fatalf("Send of %d succeeded after a refused Send", n)
			}
			accepted = append(accepted, strconv.Itoa(n))
		}
		var texts []string
		select {
		case texts = <-got:
		case <-time.After(10 * time.Second):
			t.Fatal("no close frame")
		}
		if !slices.Equal(texts, accepted) {
			t.Fatalf("the peer got %d messages, %d were accepted", len(texts), len(accepted))
		}
		within(t, closed, "Close did not return")
		if err := server.Send("after"); err == nil {
			t.Fatal("Send accepted a message after Close returned")
		}
		peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
		waitDone(t, server)
	}
}

// Accepted messages that the peer does not take within the grace are
// dropped with the connection, and their bytes leave the budgets.
func TestCloseDropsWhatTheGraceCuts(t *testing.T) {
	pa, b := net.Pipe()
	defer pa.Close()
	defer b.Close()
	server := newConn(pa, bufio.NewReader(pa), false)
	server.sharedBudget = new(Budget)
	server.grace = 100 * time.Millisecond
	go server.writer()
	for _, m := range []string{"one", "two", "three"} {
		if err := server.Send(m); err != nil {
			t.Fatal(err)
		}
	}
	server.Close(1000, "bye")
	waitDone(t, server) // the peer read nothing
	if server.Budget().Used() != 0 || server.sharedBudget.Used() != 0 {
		t.Fatal("dropped messages stayed charged")
	}
	b.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := b.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("the peer read %d bytes, %v after the grace", n, err)
	}
	if err := server.Send("later"); err == nil {
		t.Fatal("Send accepted a message after Close")
	}
}

// The owner's reader reads a control frame after Close but before Close's
// deadline: a ping is still answered, and the peer's close frame still ends
// the wait at once, both read by the owner's reader rather than the wait.
func TestOwnerReaderHandlesControlFramesAfterClose(t *testing.T) {
	t.Run("ping", func(t *testing.T) {
		server, a, b, br := pipeServer(t)
		read := readAsync(server, 1<<20)
		waitReading(t, a, 0)
		server.Close(1000, "bye")                                 // its close frame waits for the peer to read
		peerFrame(t, b, OpPing, []byte("before the close frame")) // the owner's reader reads it
		if p := closeAndPong(t, br); p != "before the close frame" {
			t.Fatalf("answer to the ping: %q", p)
		}
		wantErrClosed(t, read)
		peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
		waitDone(t, server)
	})
	t.Run("crossing close frames", func(t *testing.T) {
		server, a, b, br := pipeServer(t)
		read := readAsync(server, 1<<20)
		waitReading(t, a, 0)
		server.Close(1000, "bye")
		peerFrame(t, b, OpClose, []byte{0x03, 0xE8}) // the peer closes too
		readServerFrame(t, br)
		wantErrClosed(t, read)
		waitDone(t, server) // both close frames: no wait, though the peer stays
	})
}

// A message begun before Close and finished after it does not reach the
// owner.
func TestNoMessageBegunBeforeClose(t *testing.T) {
	server, a, b, br := pipeServer(t)
	read := readAsync(server, 1<<20)
	waitReading(t, a, 0)
	n := a.starts.Load()
	peerRaw(t, b, peerFrameBytes(false, OpText, []byte("begun ")))
	waitReading(t, a, n) // the reader holds the first fragment and waits
	server.Close(1000, "bye")
	peerRaw(t, b, peerFrameBytes(true, OpCont, []byte("before Close")))
	wantErrClosed(t, read)
	readServerFrame(t, br)
	peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
	waitDone(t, server)
}

// A protocol error that the owner's reader reads after Close loses the
// stream position, as one before Close does: the wait then discards bytes
// and does not end at the peer's close frame.
func TestProtocolErrorAfterCloseDrainsUntilEnd(t *testing.T) {
	server, a, b, br := pipeServer(t)
	read := readAsync(server, 1<<20)
	waitReading(t, a, 0)
	server.Close(1000, "bye")
	peerRaw(t, b, []byte{0x81, 0x00}) // unmasked: a protocol error
	wantErrClosed(t, read)
	readServerFrame(t, br)
	peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
	peerFrame(t, b, OpText, []byte("still read")) // fails if the wait ended at the close frame
	b.Close()
	waitDone(t, server)
}

// A control frame longer than 125 bytes during the wait ends it at once,
// with no answer: the server closes the connection.
func TestLongControlFrameEndsTheWait(t *testing.T) {
	for _, op := range []byte{OpPing, OpPong} {
		t.Run(strconv.Itoa(int(op)), func(t *testing.T) {
			server, a, b, br := pipeServer(t)
			read := readAsync(server, 1<<20)
			waitReading(t, a, 0)
			server.Close(1000, "bye")
			readServerFrame(t, br)
			wantErrClosed(t, read)
			go b.Write(peerFrameBytes(true, op, make([]byte, 200))) // the server stops reading it
			var h [2]byte
			_, err := io.ReadFull(br, h[:])
			var ne net.Error
			switch {
			case err == nil:
				t.Fatalf("the wait answered a 200-byte control frame with frame %x", h)
			case errors.As(err, &ne) && ne.Timeout():
				t.Fatal("the wait went on after a 200-byte control frame")
			}
			waitDone(t, server)
		})
	}
}

// In the wait Flats only finds where frames end. A frame that breaks the
// masking, reserved-bit or fragmentation rules is handled as the kind its
// opcode names: a ping still gets its pong, a close frame ends the wait, and
// a data frame is discarded while the wait goes on.
func TestWaitHandlesAFrameByItsOpcode(t *testing.T) {
	ping := []byte("still there")
	reserved := peerFrameBytes(true, OpPing, ping)
	reserved[0] |= 0x40 // RSV1
	cases := []struct {
		name  string
		frame []byte
		then  string // "pong", "close" or "data"
	}{
		{"unmasked ping", append([]byte{0x80 | OpPing, byte(len(ping))}, ping...), "pong"},
		{"ping with a reserved bit", reserved, "pong"},
		{"ping without FIN", peerFrameBytes(false, OpPing, ping), "pong"},
		{"unmasked close frame", []byte{0x80 | OpClose, 2, 0x03, 0xE8}, "close"},
		{"unmasked text frame", []byte{0x80 | OpText, 4, 'l', 'a', 't', 'e'}, "data"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, a, b, br := pipeServer(t)
			read := readAsync(server, 1<<20)
			waitReading(t, a, 0)
			server.Close(1000, "bye")
			readServerFrame(t, br)
			wantErrClosed(t, read) // only the wait reads from here on
			peerRaw(t, b, tc.frame)
			switch tc.then {
			case "pong":
				if op, p := readServerFrame(t, br); op != OpPong || string(p) != string(ping) {
					t.Fatalf("answer to the ping: op %d %q", op, p)
				}
				peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
			case "data":
				peerFrame(t, b, OpPing, []byte("p")) // fails if the frame ended the wait
				if op, p := readServerFrame(t, br); op != OpPong || string(p) != "p" {
					t.Fatalf("answer to a ping: op %d %q", op, p)
				}
				peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
			}
			waitDone(t, server) // a minute of grace: a close frame ended it
		})
	}
}

// The wait keeps its sending side open on a transport that can half-close:
// after the close frame, a ping from the peer still gets its pong.
func TestCloseKeepsItsSendingSideOpen(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peer, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.(interface{ CloseWrite() error }); !ok {
		t.Fatal("the accepted TCP connection cannot half-close")
	}
	server := newConn(c, bufio.NewReader(c), false)
	server.grace = time.Minute
	go server.writer()
	server.Close(1000, "bye")
	peer.SetDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(peer)
	readServerFrame(t, br)
	peerFrame(t, peer, OpPing, []byte("open?"))
	if op, p := readServerFrame(t, br); op != OpPong || string(p) != "open?" {
		t.Fatalf("answer to a ping after the close frame: op %d %q", op, p)
	}
	peerFrame(t, peer, OpClose, []byte{0x03, 0xE8})
	waitDone(t, server)
}

// A ReadMessage that passed its checks just before Close and then finds the
// wait holding the read lock returns at once instead of waiting for it.
func TestReadLockWaitEndsAtClose(t *testing.T) {
	server, a, _, br := pipeServer(t)
	atLock, release := make(chan struct{}), make(chan struct{})
	server.beforeReadLock = func() { close(atLock); <-release }
	read := readAsync(server, 1<<20)
	within(t, atLock, "ReadMessage did not reach its lock")
	n := a.starts.Load()
	server.Close(1000, "bye")
	readServerFrame(t, br)
	waitReading(t, a, n) // the wait holds the lock and reads
	close(release)
	wantErrClosed(t, read)
}

// With a limit below 125 bytes, a control frame the owner's reader reads
// after Close is still a control frame, whatever its kind: a ping is
// answered with its whole payload, a pong is ignored, the peer's close frame
// ends the wait at once, and nothing panics.
func TestSmallLimitControlFramesAfterClose(t *testing.T) {
	long := make([]byte, 110)
	for i := range long {
		long[i] = byte('a' + i%26)
	}
	closing := append([]byte{0x03, 0xE8}, long[:108]...) // 1000 and a 108-byte reason
	for _, tc := range []struct {
		name    string
		op      byte
		payload []byte
	}{
		{"ping", OpPing, long},
		{"pong", OpPong, long},
		{"close", OpClose, closing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, a, b, br := pipeServer(t)
			read := readAsync(server, 100)
			waitReading(t, a, 0)
			server.Close(1000, "bye")
			peerFrame(t, b, tc.op, tc.payload) // the owner's reader reads it
			switch tc.op {
			case OpPing:
				if p := closeAndPong(t, br); p != string(long) {
					t.Fatalf("answer to a 110-byte ping: %d bytes", len(p))
				}
			default:
				readServerFrame(t, br)
			}
			wantErrClosed(t, read)
			if tc.op != OpClose {
				peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
			}
			waitDone(t, server) // a minute of grace: the close frames ended it
		})
	}
}

// Close's deadline cuts the discard of a data frame over the owner's limit.
// The wait discards the rest of that frame, then reads frames again.
func TestCloseCutsADiscardedFrame(t *testing.T) {
	server, a, b, br := pipeServer(t)
	read := readAsync(server, 1000)
	waitReading(t, a, 0)
	server.Close(1000, "bye")
	frame := peerFrameBytes(true, OpBinary, make([]byte, 2000))
	n := a.starts.Load()
	peerRaw(t, b, frame[:8+500]) // the header, the mask key and 500 bytes
	waitReading(t, a, n)         // the reader discards and waits for the rest
	readServerFrame(t, br)
	within(t, a.kicked, "Close set no deadline to end the read")
	wantErrClosed(t, read)
	peerRaw(t, b, frame[8+500:])
	peerFrame(t, b, OpPing, []byte("p"))
	if op, p := readServerFrame(t, br); op != OpPong || string(p) != "p" {
		t.Fatalf("answer to a ping: op %d %q", op, p)
	}
	peerFrame(t, b, OpClose, []byte{0x03, 0xE8})
	waitDone(t, server)
}
