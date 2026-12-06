package wsconn

import (
	"bufio"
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
