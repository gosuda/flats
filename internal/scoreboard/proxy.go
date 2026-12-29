package scoreboard

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// proxy passes connections on to a host and holds what the host answers for a
// while, so that a trial can make one side slower without changing its code.
// It does not look at the bytes, so it serves HTTP and WebSocket alike.
type proxy struct {
	listener net.Listener
	target   string
	hold     atomic.Int64 // nanoseconds

	mu     sync.Mutex
	conns  map[net.Conn]bool
	closed bool
	wg     sync.WaitGroup
}

// newProxy listens on ::1, on the port that the host has on 127.0.0.1. The host
// refuses a Host header with another port than its own.
func newProxy(port string) (*proxy, error) {
	l, err := net.Listen("tcp", net.JoinHostPort("::1", port))
	if err != nil {
		return nil, err
	}
	p := &proxy{listener: l, target: net.JoinHostPort("127.0.0.1", port), conns: map[net.Conn]bool{}}
	p.wg.Go(p.serve)
	return p, nil
}

// delay sets how long every answer is held from now on.
func (p *proxy) delay(d time.Duration) { p.hold.Store(int64(d)) }

func (p *proxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return // closed
		}
		if !p.keep(client) {
			return
		}
		p.wg.Go(func() { p.pass(client) })
	}
}

// keep remembers a connection for close. It closes the connection itself when
// the proxy is closed already.
func (p *proxy) keep(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		c.Close()
		return false
	}
	p.conns[c] = true
	return true
}

func (p *proxy) drop(c net.Conn) {
	c.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.conns, c)
}

func (p *proxy) pass(client net.Conn) {
	defer p.drop(client)
	host, err := net.Dial("tcp", p.target)
	if err != nil || !p.keep(host) {
		return // the client sees a closed connection, as when no host listens
	}
	defer p.drop(host)
	var up sync.WaitGroup
	up.Go(func() {
		io.Copy(host, client)
		closeWrite(host)
	})
	p.answer(client, host)
	closeWrite(client)
	up.Wait()
}

func closeWrite(c net.Conn) {
	if t, ok := c.(*net.TCPConn); ok {
		t.CloseWrite()
	}
}

// busyWait is the longest programmed precision-spin window of one part.
const busyWait = time.Millisecond

// waitUntil returns at due. At the end of the wait it keeps a core busy instead
// of sleeping. On a Mac a sleep of 1 ms can take 2 ms, and an idle core slows the
// next request as well. When a sleep wakes early, the loop sleeps again while
// more than the precision window remains.
func waitUntil(due time.Time) {
	for {
		remaining := time.Until(due)
		if remaining <= busyWait {
			break
		}
		time.Sleep(remaining - busyWait)
	}
	for time.Now().Before(due) {
	}
}

// held is a part of an answer and when it may go on.
type held struct {
	bytes []byte
	due   time.Time
}

// answer copies from the host to the client. Every part waits as long as the
// others, so a large answer is late by the delay once and not once for each
// part.
func (p *proxy) answer(client, host net.Conn) {
	parts := make(chan held, 1024)
	var read sync.WaitGroup
	read.Go(func() {
		defer close(parts)
		for {
			b := make([]byte, 32<<10)
			n, err := host.Read(b)
			if n > 0 {
				parts <- held{b[:n], time.Now().Add(time.Duration(p.hold.Load()))}
			}
			if err != nil {
				return
			}
		}
	})
	defer read.Wait()
	for part := range parts {
		waitUntil(part.due)
		if _, err := client.Write(part.bytes); err != nil {
			p.drop(host) // ends the reader
			for range parts {
			}
			return
		}
	}
}

// close ends the proxy and every connection through it.
func (p *proxy) close() error {
	p.mu.Lock()
	p.closed = true
	err := p.listener.Close()
	for c := range p.conns {
		err = errors.Join(err, c.Close())
	}
	p.mu.Unlock()
	p.wg.Wait()
	return err
}
