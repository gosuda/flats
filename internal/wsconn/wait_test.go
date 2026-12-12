package wsconn

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countConn counts the bytes the server reads and writes.
type countConn struct {
	net.Conn
	read, written atomic.Int64
}

func (c *countConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.read.Add(int64(n))
	return n, err
}

func (c *countConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.written.Add(int64(n))
	return n, err
}

// tcpServer is a server Conn on a TCP pair, which buffers what neither side
// reads yet, with a minute of grace so that an early end of Close is not the
// timer.
func tcpServer(t *testing.T) (*Conn, *countConn, net.Conn, *bufio.Reader) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peer, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	cc := &countConn{Conn: c}
	t.Cleanup(func() { peer.Close(); c.Close() })
	server := newConn(cc, bufio.NewReader(cc), false)
	server.grace = time.Minute
	go server.writer()
	peer.SetDeadline(time.Now().Add(30 * time.Second))
	return server, cc, peer, bufio.NewReader(peer)
}

// flood writes frame to the peer's side until total bytes went out or a
// write fails, and reads and drops what the server sends meanwhile.
func flood(peer net.Conn, br *bufio.Reader, frame []byte, total int) {
	go io.Copy(io.Discard, br)
	chunk := make([]byte, 0, 64<<10)
	for len(chunk)+len(frame) <= cap(chunk) || len(chunk) == 0 {
		chunk = append(chunk, frame...)
	}
	go func() {
		for sent := 0; sent < total; sent += len(chunk) {
			if _, err := peer.Write(chunk); err != nil {
				return
			}
		}
	}()
}

// A pong that cannot be written ends the wait: there is no wait for a peer
// that stopped reading, though the grace is a minute.
func TestAPongThatCannotBeWrittenEndsTheWait(t *testing.T) {
	server, a, b, br := pipeServer(t) // net.Pipe: a write waits for the peer's read
	server.writeTimeout = 100 * time.Millisecond
	read := readAsync(server, 1<<20)
	waitReading(t, a, 0)
	server.Close(1000, "bye")
	readServerFrame(t, br)
	wantErrClosed(t, read)
	peerFrame(t, b, OpPing, []byte("p")) // then the peer reads nothing
	waitDone(t, server)
}

// Close's wait reads at most waitReadMax bytes from the peer, every frame
// with its header counted, control frames included, and in the raw drain
// after a protocol error; then it ends. A whole message within the
// largest limit a caller uses still fits.
func TestTheWaitReadsAtMostItsLimit(t *testing.T) {
	const slack = 64 << 10 // the bufio.Reader reads ahead
	floods := []struct {
		name  string
		frame []byte
	}{
		{"data frames", peerFrameBytes(true, OpBinary, make([]byte, 1<<20))},
		{"pongs", peerFrameBytes(true, OpPong, []byte("p"))},
		{"pings", peerFrameBytes(true, OpPing, []byte(strings.Repeat("p", 125)))},
		{"empty data frames", peerFrameBytes(true, OpText, nil)},
	}
	for _, tc := range floods {
		t.Run(tc.name, func(t *testing.T) {
			server, cc, peer, br := tcpServer(t)
			server.Close(1000, "bye")
			readServerFrame(t, br)
			read, written := cc.read.Load(), cc.written.Load()
			flood(peer, br, tc.frame, 16<<20)
			waitDone(t, server)
			if n := cc.read.Load() - read; n > waitReadMax+slack {
				t.Fatalf("the wait read %d bytes, more than %d", n, waitReadMax)
			}
			if n := cc.written.Load() - written; n > waitReadMax {
				t.Fatalf("the wait wrote %d bytes of pongs", n)
			}
		})
	}
	t.Run("a frame of 1 GiB", func(t *testing.T) {
		server, cc, peer, br := tcpServer(t)
		server.Close(1000, "bye")
		readServerFrame(t, br)
		read := cc.read.Load()
		f := peerFrameBytes(true, OpBinary, nil)
		header := append([]byte{f[0], 0x80 | 127, 0, 0, 0, 0x40, 0, 0, 0, 0}, peerKey[:]...)
		if _, err := peer.Write(header); err != nil { // and then nothing
			t.Fatal(err)
		}
		waitDone(t, server)
		if n := cc.read.Load() - read; n > slack {
			t.Fatalf("the wait read %d bytes", n)
		}
	})
	t.Run("after a protocol error", func(t *testing.T) {
		server, cc, peer, br := tcpServer(t)
		peer.Write([]byte{0x81, 0x00}) // unmasked: the stream position is lost
		_, err := server.ReadMessage(1 << 20)
		ce, ok := err.(*CloseError)
		if !ok || ce.Code != 1002 {
			t.Fatalf("read: %v", err)
		}
		server.Close(1002, ce.Reason)
		readServerFrame(t, br)
		read := cc.read.Load()
		flood(peer, br, peerFrameBytes(true, OpBinary, make([]byte, 1<<20)), 16<<20)
		waitDone(t, server)
		if n := cc.read.Load() - read; n > waitReadMax+slack {
			t.Fatalf("the drain read %d bytes, more than %d", n, waitReadMax)
		}
	})
	t.Run("a whole message fits", func(t *testing.T) {
		server, _, peer, br := tcpServer(t)
		server.Close(1000, "bye")
		readServerFrame(t, br)
		const part = 64 << 10
		for i := range (1 << 20) / part {
			op, fin := byte(OpCont), i == (1<<20)/part-1
			if i == 0 {
				op = OpText
			}
			peerRaw(t, peer, peerFrameBytes(fin, op, make([]byte, part)))
		}
		peerFrame(t, peer, OpPing, []byte("p"))
		if op, p := readServerFrame(t, br); op != OpPong || string(p) != "p" {
			t.Fatalf("answer to a ping after a whole message: op %d %q", op, p)
		}
		peerFrame(t, peer, OpClose, []byte{0x03, 0xE8})
		waitDone(t, server)
	})
}

// A message over max, refused with 1009, leaves the stream at a known
// position, and so does a read that timed out between the frames of a
// message: Close's wait reads frames, answers a ping and ends at the peer's
// close frame, as a browser that answers 1009 expects.
func TestCloseAfterAMessageTooBigReadsFrames(t *testing.T) {
	cases := []struct {
		name    string
		send    [][]byte
		timeout bool // the owner's read times out after send
	}{
		{"a message over max", [][]byte{peerFrameBytes(false, OpText, make([]byte, 600)), peerFrameBytes(true, OpCont, make([]byte, 600))}, false},
		{"a frame over max", [][]byte{peerFrameBytes(true, OpText, make([]byte, 2000))}, false},
		{"a timeout between frames", [][]byte{peerFrameBytes(false, OpText, make([]byte, 100))}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _, peer, br := tcpServer(t)
			if tc.timeout {
				server.readIdleTimeout = 100 * time.Millisecond
			}
			for _, f := range tc.send {
				peerRaw(t, peer, f)
			}
			_, err := server.ReadMessage(1000)
			switch ce, ok := err.(*CloseError); {
			case tc.timeout:
				var ne net.Error
				if !errors.As(err, &ne) || !ne.Timeout() {
					t.Fatalf("read: %v, want a timeout", err)
				}
				server.Close(1001, "idle timeout")
			case !ok || ce.Code != 1009:
				t.Fatalf("read: %v, want 1009", err)
			default:
				server.Close(ce.Code, ce.Reason)
			}
			readServerFrame(t, br)
			peerFrame(t, peer, OpPing, []byte("p"))
			if op, p := readServerFrame(t, br); op != OpPong || string(p) != "p" {
				t.Fatalf("answer to a ping: op %d %q", op, p)
			}
			peerFrame(t, peer, OpClose, []byte{0x03, 0xF1})
			waitDone(t, server)
		})
	}
}

// A protocol error (1002) found after a frame was read whole still makes
// Close's wait discard raw bytes: it does not take the peer's close frame
// as the end (RFC 6455 section 7.1.7), as for one found inside a frame.
func TestCloseAfterAProtocolErrorIgnoresThePeersCloseFrame(t *testing.T) {
	cases := []struct {
		name string
		send [][]byte
	}{
		{"an unknown opcode", [][]byte{peerFrameBytes(true, 0x3, []byte("x"))}},
		{"a continuation without a message", [][]byte{peerFrameBytes(true, OpCont, []byte("x"))}},
		{"a data frame inside a message", [][]byte{peerFrameBytes(false, OpText, []byte("a")), peerFrameBytes(true, OpText, []byte("b"))}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _, b, br := pipeServer(t)
			read := readAsync(server, 1<<20)
			for _, f := range tc.send {
				peerRaw(t, b, f)
			}
			var err error
			select {
			case err = <-read:
			case <-time.After(10 * time.Second):
				t.Fatal("the read did not end")
			}
			ce, ok := err.(*CloseError)
			if !ok || ce.Code != 1002 {
				t.Fatalf("read: %v, want 1002", err)
			}
			server.Close(1002, ce.Reason)
			readServerFrame(t, br)
			peerFrame(t, b, OpClose, []byte{0x03, 0xEA})
			peerFrame(t, b, OpText, []byte("still read")) // fails if the wait ended at the close frame
			b.Close()
			waitDone(t, server)
		})
	}
}

// A message refused with 1009 whose rest is longer than what Close's wait
// reads ends the wait: a frame at once, without reading its rest; a
// message in further frames after the wait read up to its limit. The peer
// may then see a reset instead of the 1009, depending on the platform, so
// only the end of the wait is asserted.
func TestARefusedMessageBeyondTheLimitEndsTheWait(t *testing.T) {
	const slack = 64 << 10
	t.Run("one frame", func(t *testing.T) {
		server, cc, peer, br := tcpServer(t)
		go io.Copy(io.Discard, br)
		f := peerFrameBytes(true, OpBinary, nil)
		header := append([]byte{f[0], 0x80 | 127, 0, 0, 0, 0, 0, 0xC0, 0, 0}, peerKey[:]...) // 12 MiB
		peerRaw(t, peer, append(header, make([]byte, 64<<10)...))                            // and then nothing
		_, err := server.ReadMessage(1 << 20)
		if ce, ok := err.(*CloseError); !ok || ce.Code != 1009 {
			t.Fatalf("read: %v, want 1009", err)
		}
		read := cc.read.Load()
		server.Close(1009, "message too big")
		waitDone(t, server)
		if n := cc.read.Load() - read; n > slack {
			t.Fatalf("the wait read %d bytes of the refused frame", n)
		}
	})
	t.Run("a message in frames", func(t *testing.T) {
		server, cc, peer, br := tcpServer(t)
		go io.Copy(io.Discard, br)
		go func() {
			if _, err := peer.Write(peerFrameBytes(false, OpText, make([]byte, 64<<10))); err != nil {
				return
			}
			part := peerFrameBytes(false, OpCont, make([]byte, 64<<10))
			for range 12 << 4 { // 12 MiB in all
				if _, err := peer.Write(part); err != nil {
					return
				}
			}
		}()
		_, err := server.ReadMessage(1 << 20)
		if ce, ok := err.(*CloseError); !ok || ce.Code != 1009 {
			t.Fatalf("read: %v, want 1009", err)
		}
		read := cc.read.Load()
		server.Close(1009, "message too big")
		waitDone(t, server)
		if n := cc.read.Load() - read; n > waitReadMax+slack {
			t.Fatalf("the wait read %d bytes, more than %d", n, waitReadMax)
		}
	})
}

// CloseBy's deadline ends the wait for the peer, also of a close begun
// earlier, while the close frame still goes out first. Each case has a
// minute of grace, so only the deadline can end the wait.
func TestCloseByEndsTheWaitAtItsDeadline(t *testing.T) {
	t.Run("a deadline ahead", func(t *testing.T) {
		server, _, _, br := tcpServer(t)
		server.CloseBy(1001, "going away", time.Now().Add(100*time.Millisecond))
		if op, p := readServerFrame(t, br); op != OpClose || string(p[2:]) != "going away" {
			t.Fatalf("frame: op %d %q", op, p)
		}
		waitDone(t, server) // the peer answers nothing
	})
	t.Run("a deadline already past", func(t *testing.T) {
		server, _, _, br := tcpServer(t)
		server.CloseBy(1001, "late", time.Now().Add(-time.Second))
		if op, p := readServerFrame(t, br); op != OpClose || string(p[2:]) != "late" {
			t.Fatalf("frame: op %d %q", op, p)
		}
		waitDone(t, server)
	})
	t.Run("a wait already running", func(t *testing.T) {
		server, a, _, br := pipeServer(t)
		read := readAsync(server, 1<<20)
		waitReading(t, a, 0)
		n := a.starts.Load()
		server.Close(1000, "bye")
		readServerFrame(t, br)
		wantErrClosed(t, read)
		waitReading(t, a, n) // the wait reads; the peer answers nothing
		server.CloseBy(1001, "server restarting", time.Now().Add(100*time.Millisecond))
		waitDone(t, server)
		if code, reason := server.CloseStatus(); code != 1000 || reason != "bye" {
			t.Fatalf("close status %d %q, want the first close's", code, reason)
		}
	})
	t.Run("a close frame behind a queued message", func(t *testing.T) {
		server, _, _, br := pipeServer(t) // net.Pipe: the writer waits for the peer
		if err := server.Send("queued"); err != nil {
			t.Fatal(err)
		}
		server.Close(1000, "bye")
		server.CloseBy(1001, "server restarting", time.Now().Add(100*time.Millisecond))
		if op, p := readServerFrame(t, br); op != OpText || string(p) != "queued" {
			t.Fatalf("first frame: op %d %q", op, p)
		}
		if op, p := readServerFrame(t, br); op != OpClose || string(p[2:]) != "bye" {
			t.Fatalf("second frame: op %d %q", op, p)
		}
		waitDone(t, server)
	})
}

// Of two CloseBy deadlines the earlier one ends the wait, whichever comes
// first. The wait is already running when the second CloseBy comes, and the
// grace is a minute, so only the earlier deadline can end it in time.
func TestTheEarlierCloseByDeadlineWins(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second time.Duration
	}{
		{"the later one first", time.Hour, 100 * time.Millisecond},
		{"the earlier one first", 100 * time.Millisecond, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, a, _, br := pipeServer(t)
			read := readAsync(server, 1<<20)
			waitReading(t, a, 0)
			n := a.starts.Load()
			server.CloseBy(1000, "bye", time.Now().Add(tc.first))
			readServerFrame(t, br)
			wantErrClosed(t, read)
			waitReading(t, a, n) // the wait reads; the peer answers nothing
			server.CloseBy(1001, "server restarting", time.Now().Add(tc.second))
			waitDone(t, server)
		})
	}
}
