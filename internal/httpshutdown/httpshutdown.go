// Package httpshutdown keeps http.Server.Shutdown from waiting on connections
// that have not sent the headers of a request.
package httpshutdown

import (
	"net"
	"net/http"
	"reflect"
	"sync"
)

// CloseUnstarted makes Shutdown of srv close at once every connection that
// has not yet sent the headers of its first request (http.StateNew).
// Shutdown counts such a connection as busy until it is more than 5 s old,
// although it serves no request read after Shutdown began. Requests whose
// headers have arrived, including those whose body is still arriving, are
// left to Shutdown's drain.
//
// Call it after building srv and before it serves. It chains the ConnState
// hook srv has then; assigning srv.ConnState later drops the routine. A
// connection whose value is not comparable cannot be a map key, so it is not
// tracked and keeps net/http's behavior; that includes a comparable wrapper
// whose interface field holds such a value. A nil connection, or a nil
// pointer in one, is not tracked either. Connections are closed outside
// the routine's lock, so a slow Close, such as a TLS close_notify, delays
// only that connection. Use it only on a server that speaks HTTP/1. For an
// HTTP/2 connection net/http leaves StateNew without calling the hook, so
// Shutdown would close that connection with its requests.
func CloseUnstarted(srv *http.Server) {
	t := &tracker{unstarted: map[net.Conn]struct{}{}}
	prev := srv.ConnState
	srv.ConnState = func(c net.Conn, st http.ConnState) {
		t.track(c, st)
		if prev != nil {
			prev(c, st)
		}
	}
	srv.RegisterOnShutdown(t.closeAll)
}

type tracker struct {
	mu        sync.Mutex
	unstarted map[net.Conn]struct{} // nil once closing
	closing   bool
}

// track keeps c while it is in StateNew. Once Shutdown has begun, it closes a
// connection that enters StateNew instead.
func (t *tracker) track(c net.Conn, st http.ConnState) {
	if !trackable(c) {
		return
	}
	t.mu.Lock()
	if st != http.StateNew {
		delete(t.unstarted, c)
		t.mu.Unlock()
		return
	}
	closing := t.closing
	if !closing {
		t.unstarted[c] = struct{}{}
	}
	t.mu.Unlock()
	if closing {
		c.Close()
	}
}

// trackable reports whether c can be kept in the set and closed. A nil
// connection, or a nil pointer in one, has nothing to close, and its Close may
// panic. Hashing panics on a value that is not comparable, also on one held in
// an interface field of a comparable struct or array, so those two kinds are
// checked value by value. Any other comparable kind holds no interface value,
// so its type decides. That keeps Value.Comparable, which allocates, off the
// state changes of the *net.TCPConn a listener accepts.
func trackable(c net.Conn) bool {
	if c == nil {
		return false
	}
	ty := reflect.TypeOf(c)
	if !ty.Comparable() {
		return false
	}
	switch ty.Kind() {
	case reflect.Pointer:
		return !reflect.ValueOf(c).IsNil()
	case reflect.Struct, reflect.Array:
		return reflect.ValueOf(c).Comparable()
	}
	return true
}

// closeAll runs in a goroutine of Shutdown, after Shutdown has marked the
// server as shutting down and closed its listeners.
func (t *tracker) closeAll() {
	t.mu.Lock()
	t.closing = true
	conns := t.unstarted
	t.unstarted = nil
	t.mu.Unlock()
	for c := range conns {
		c.Close()
	}
}
