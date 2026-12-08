package httpshutdown

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/ostest"
)

// serve starts srv on a loopback listener with CloseUnstarted applied.
func serve(t *testing.T, h http.Handler) (*http.Server, net.Listener) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	CloseUnstarted(srv)
	go srv.Serve(ln)
	t.Cleanup(func() {
		srv.Close()
		ln.Close()
	})
	return srv, ln
}

// oneShot sends each request on a connection of its own. Its timeout only
// bounds a hang.
var oneShot = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}

// accepted returns once Serve has accepted every connection dialled before
// it: Serve accepts in order, so a request answered on a later connection
// proves it.
func accepted(t *testing.T, addr string) {
	t.Helper()
	res, err := oneShot.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
}

// closedByServer reports whether the other end closed c: a read sees EOF or
// a reset rather than its deadline.
func closedByServer(c net.Conn) bool {
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := c.Read(make([]byte, 1))
	var ne net.Error
	return err != nil && !(errors.As(err, &ne) && ne.Timeout())
}

// shutdownBelowFiveSeconds is a deadline Shutdown misses by construction while
// it counts a connection that sent no request as busy for 5 s.
const shutdownBelowFiveSeconds = 4 * time.Second

func shutdown(srv *http.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownBelowFiveSeconds)
	defer cancel()
	return srv.Shutdown(ctx)
}

var ok = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })

func TestShutdownClosesSilentConnection(t *testing.T) {
	srv, ln := serve(t, ok)
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	accepted(t, ln.Addr().String())
	if err := shutdown(srv); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !closedByServer(c) {
		t.Fatal("the silent connection stayed open")
	}
}

func TestShutdownClosesPartialRequest(t *testing.T) {
	srv, ln := serve(t, ok)
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: x\r\n")
	accepted(t, ln.Addr().String())
	if err := shutdown(srv); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !closedByServer(c) {
		t.Fatal("the connection with a partial request stayed open")
	}
}

// A Go client whose request gave up before its dial finished keeps the dial
// in its pool without sending anything on it.
func TestShutdownClosesUnusedTransportDial(t *testing.T) {
	srv, ln := serve(t, ok)
	dialling, release, dialled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var kept *watchedConn
	tr := &http.Transport{DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
		close(dialling)
		<-release
		c, err := (&net.Dialer{}).Dial(network, addr)
		if err == nil {
			kept = &watchedConn{Conn: c, closed: make(chan struct{})}
			c = kept
		}
		close(dialled)
		return c, err
	}}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+ln.Addr().String()+"/", nil)
	done := make(chan error, 1)
	go func() {
		_, err := tr.RoundTrip(req)
		done <- err
	}()
	<-dialling
	cancel()
	if err := <-done; err == nil {
		t.Fatal("the cancelled request succeeded")
	}
	close(release)
	<-dialled
	accepted(t, ln.Addr().String())
	if kept == nil || kept.isClosed() {
		t.Fatal("the transport did not keep the dial its cancelled request started; the test no longer covers that client")
	}
	if err := shutdown(srv); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-kept.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the transport's unused connection stayed open after Shutdown")
	}
}

// watchedConn reports when its owner closes it.
type watchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *watchedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (c *watchedConn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// The precondition of TestShutdownClosesUnusedTransportDial: the transport
// keeps the dial of a cancelled request instead of closing it. Every later
// dial fails, so a later request succeeds only on that connection. The
// transport puts it in its pool or hands it straight to a request already
// waiting for one; either way GotConn reports that connection.
func TestTransportKeepsCancelledDial(t *testing.T) {
	_, ln := serve(t, ok)
	dialling, release := make(chan struct{}), make(chan struct{})
	first := make(chan net.Conn, 1)
	var dials atomic.Int32
	tr := &http.Transport{DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
		if dials.Add(1) > 1 {
			return nil, errors.New("only the first dial may connect")
		}
		close(dialling)
		<-release
		c, err := (&net.Dialer{}).Dial(network, addr)
		if err == nil {
			first <- c
		}
		return c, err
	}}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+ln.Addr().String()+"/", nil)
	done := make(chan error, 1)
	go func() {
		_, err := tr.RoundTrip(req)
		done <- err
	}()
	<-dialling
	cancel()
	<-done
	close(release)
	var used net.Conn
	var err error
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { used = i.Conn }}
		r, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), "GET", "http://"+ln.Addr().String()+"/", nil)
		var res *http.Response
		if res, err = tr.RoundTrip(r); err == nil {
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			break
		}
	}
	if err != nil {
		t.Fatalf("the transport did not keep the cancelled dial: %v", err)
	}
	select {
	case c := <-first:
		if used != c {
			t.Fatalf("the request used %v, not the cancelled dial %v", used.LocalAddr(), c.LocalAddr())
		}
	default:
		t.Fatal("a request succeeded although the cancelled dial did not connect")
	}
}

func TestShutdownDrainsRequestInProgress(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	srv, ln := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		fmt.Fprint(w, "finished")
	}))
	type result struct {
		body string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		res, err := oneShot.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			got <- result{err: err}
			return
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		got <- result{string(b), err}
	}()
	<-entered
	stopped := make(chan error, 1)
	go func() {
		// The drain needs no deadline below 5 s; this one only bounds a hang.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		stopped <- srv.Shutdown(ctx)
	}()
	for deadline := time.Now().Add(10 * time.Second); !ostest.ListenerClosed(t, ln); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Shutdown did not close the listener")
		}
	}
	close(release)
	if r := <-got; r.err != nil || r.body != "finished" {
		t.Fatalf("request in progress: %q %v", r.body, r.err)
	}
	if err := <-stopped; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestConnectionNewAfterShutdownBeganIsClosed(t *testing.T) {
	srv := &http.Server{}
	var states []http.ConnState
	srv.ConnState = func(_ net.Conn, st http.ConnState) { states = append(states, st) }
	CloseUnstarted(srv)
	other, otherPeer := net.Pipe()
	defer otherPeer.Close()
	all := []http.ConnState{http.StateNew, http.StateActive, http.StateIdle, http.StateHijacked, http.StateClosed}
	for _, st := range all {
		srv.ConnState(other, st)
	}
	if !slices.Equal(states, all) {
		t.Fatalf("the earlier ConnState hook saw %v, want %v", states, all)
	}
	states = nil
	first, firstPeer := net.Pipe()
	srv.ConnState(first, http.StateNew)
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	// closeAll runs in a goroutine of Shutdown; it has run once first is closed.
	if !closedByServer(firstPeer) {
		t.Fatal("Shutdown left the tracked connection open")
	}
	late, latePeer := net.Pipe()
	srv.ConnState(late, http.StateNew)
	if !closedByServer(latePeer) {
		t.Fatal("a connection new after Shutdown began stayed open")
	}
	if want := []http.ConnState{http.StateNew, http.StateNew}; !slices.Equal(states, want) {
		t.Fatalf("the earlier ConnState hook saw %v, want %v", states, want)
	}
}

// uncomparableConn cannot be a map key: hashing it panics.
type uncomparableConn struct {
	net.Conn
	tags []string
}

// wrappedConn is a comparable type, but hashing it hashes the value in its
// interface field.
type wrappedConn struct{ net.Conn }

// The routine leaves a connection that cannot be a map key to net/http
// instead of panicking, and still passes its states to the earlier hook.
func TestUncomparableConnectionIsNotTracked(t *testing.T) {
	for _, tc := range []struct {
		name string
		wrap func(net.Conn) net.Conn
	}{
		{"slice field", func(c net.Conn) net.Conn { return uncomparableConn{Conn: c} }},
		{"in an interface field", func(c net.Conn) net.Conn { return wrappedConn{uncomparableConn{Conn: c}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &http.Server{}
			var states []http.ConnState
			srv.ConnState = func(_ net.Conn, st http.ConnState) { states = append(states, st) }
			CloseUnstarted(srv)
			a, b := net.Pipe()
			defer b.Close()
			defer a.Close()
			c := tc.wrap(a)
			srv.ConnState(c, http.StateNew)
			srv.ConnState(c, http.StateClosed)
			if want := []http.ConnState{http.StateNew, http.StateClosed}; !slices.Equal(states, want) {
				t.Fatalf("the earlier ConnState hook saw %v, want %v", states, want)
			}
		})
	}
}

// The routine leaves a nil connection, and a nil pointer in one, to the
// earlier hook without a panic: before Shutdown, and after it began, when it
// would close a new connection at once. Close on a nil *net.TCPConn panics.
func TestNilConnectionIsNotTracked(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    net.Conn
	}{
		{"nil", nil},
		{"nil *net.TCPConn", (*net.TCPConn)(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &http.Server{}
			var states []http.ConnState
			srv.ConnState = func(c net.Conn, st http.ConnState) {
				if c == tc.c {
					states = append(states, st)
				}
			}
			CloseUnstarted(srv)
			srv.ConnState(tc.c, http.StateNew)
			srv.ConnState(tc.c, http.StateClosed)
			tracked, trackedPeer := net.Pipe()
			defer trackedPeer.Close()
			srv.ConnState(tracked, http.StateNew)
			if err := srv.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			// closeAll runs in a goroutine of Shutdown; once it has closed
			// tracked, a new connection takes the path that closes it at once.
			if !closedByServer(trackedPeer) {
				t.Fatal("Shutdown left the tracked connection open")
			}
			srv.ConnState(tc.c, http.StateNew)
			if want := []http.ConnState{http.StateNew, http.StateClosed, http.StateNew}; !slices.Equal(states, want) {
				t.Fatalf("the earlier ConnState hook saw %v, want %v", states, want)
			}
		})
	}
}

// A comparable wrapper whose interface field holds a comparable value is
// tracked like the connection it wraps.
func TestComparableWrapperIsTracked(t *testing.T) {
	srv := &http.Server{}
	CloseUnstarted(srv)
	a, peer := net.Pipe()
	defer peer.Close()
	srv.ConnState(wrappedConn{a}, http.StateNew)
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !closedByServer(peer) {
		t.Fatal("Shutdown left the wrapped connection open")
	}
}

// The hook runs on every state change of every connection, the request path
// of each server included, so it allocates nothing for the *net.TCPConn a
// listener accepts.
func TestTrackingATCPConnAllocatesNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	srv := &http.Server{}
	CloseUnstarted(srv)
	states := []http.ConnState{http.StateNew, http.StateActive, http.StateIdle, http.StateActive, http.StateHijacked, http.StateClosed}
	if n := testing.AllocsPerRun(100, func() {
		for _, st := range states {
			srv.ConnState(c, st)
		}
	}); n != 0 {
		t.Fatalf("tracking a %T through %v allocated %v times per round", c, states, n)
	}
}

// countedConn counts the calls of its Close.
type countedConn struct {
	net.Conn
	closes atomic.Int32
}

func (c *countedConn) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

// A client that connects and leaves without sending anything takes its
// connection from StateNew straight to StateClosed. The routine forgets it
// then, so a later Shutdown does not close it again and such connections do
// not pile up in the set. closeAll is called directly: run by Shutdown, it
// gives no sign of having finished.
func TestConnectionClosedUnstartedIsForgotten(t *testing.T) {
	tr := &tracker{unstarted: map[net.Conn]struct{}{}}
	a, b := net.Pipe()
	defer b.Close()
	c := &countedConn{Conn: a}
	tr.track(c, http.StateNew)
	tr.track(c, http.StateClosed)
	tr.closeAll()
	if n := c.closes.Load(); n != 0 {
		t.Fatalf("Shutdown closed a connection that had already closed, %d times", n)
	}
}

// blockingConn's Close waits for release, as a TLS close_notify to a peer
// that reads nothing would.
type blockingConn struct {
	net.Conn
	closing, release chan struct{}
}

func newBlockingConn(t *testing.T) *blockingConn {
	a, b := net.Pipe()
	c := &blockingConn{Conn: a, closing: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() {
		close(c.release)
		b.Close()
	})
	return c
}

func (c *blockingConn) Close() error {
	close(c.closing)
	<-c.release
	return c.Conn.Close()
}

// The routine closes connections outside its lock, at Shutdown and when a
// connection is new after Shutdown began, so a Close that blocks holds up
// no other connection's state change.
func TestSlowCloseHoldsUpNoStateChange(t *testing.T) {
	srv := &http.Server{}
	CloseUnstarted(srv)
	inShutdown, late := newBlockingConn(t), newBlockingConn(t)
	srv.ConnState(inShutdown, http.StateNew)
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	wait := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal(what)
		}
	}
	wait(inShutdown.closing, "Shutdown did not close the tracked connection")
	go srv.ConnState(late, http.StateNew)
	wait(late.closing, "a connection new after Shutdown began waited for another connection's Close")
	other, otherPeer := net.Pipe()
	defer otherPeer.Close()
	defer other.Close()
	changed := make(chan struct{})
	go func() {
		srv.ConnState(other, http.StateClosed)
		close(changed)
	}()
	wait(changed, "a state change waited for another connection's Close")
}
