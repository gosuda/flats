package scoreboard

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// proxied serves h on a port of 127.0.0.1 and returns a proxy before it.
func proxied(t *testing.T, serve func(net.Listener)) (*proxy, string) {
	t.Helper()
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go serve(l)
	p, err := newProxy(port)
	if err != nil {
		t.Skipf("this machine has no ::1: %v", err)
	}
	return p, net.JoinHostPort("::1", port)
}

func TestProxyHoldsEachAnswerOnce(t *testing.T) {
	const parts, hold = 5, 300 * time.Millisecond
	part := bytes.Repeat([]byte("x"), 100<<10)
	p, address := proxied(t, func(l net.Listener) {
		http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for range parts {
				w.Write(part)
				w.(http.Flusher).Flush()
				time.Sleep(time.Millisecond)
			}
		}))
	})
	client := &http.Client{Transport: &http.Transport{}}
	get := func() time.Duration {
		t.Helper()
		start := time.Now()
		res, err := client.Get("http://" + address)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || !bytes.Equal(body, bytes.Repeat(part, parts)) {
			t.Fatalf("%d bytes, %v", len(body), err)
		}
		return time.Since(start)
	}
	get()
	p.delay(hold)
	for range 3 {
		// Each part held after the other would take five times as long. The
		// upper limit is loose, because other tests run beside this one.
		if took := get(); took < hold || took > 4*hold {
			t.Errorf("an answer in %d parts took %s, held for %s", parts, took, hold)
		}
	}
	p.delay(0)
	if took := get(); took >= hold {
		t.Errorf("an answer that is not held any more took %s", took)
	}
	if err := p.close(); err != nil {
		t.Error(err)
	}
	// Another process can have the port by now, so nothing asks for it.
	if _, err := p.listener.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("the listener after the end of the proxy: %v", err)
	}
}

func TestProxyPassesTheEndOn(t *testing.T) {
	p, address := proxied(t, func(l net.Listener) {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			io.WriteString(c, "bye")
			c.Close()
		}
	})
	p.delay(10 * time.Millisecond)
	c, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if b, err := io.ReadAll(c); err != nil || string(b) != "bye" {
		t.Errorf("read %q, %v; want the answer and the end", b, err)
	}

	// close must not wait for a client that keeps its connection open.
	idle, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	done := make(chan error, 1)
	go func() { done <- p.close() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("close waits for a client")
	}
}

func TestProxyWithoutAHost(t *testing.T) {
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	p, err := newProxy(port)
	if err != nil {
		t.Skipf("this machine has no ::1: %v", err)
	}
	defer p.close()
	c, err := net.Dial("tcp", net.JoinHostPort("::1", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if n, err := c.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Errorf("read %d bytes, %v; want a closed connection", n, err)
	}
}

func TestWaitUntilDoesNotReturnBeforeItsDeadline(t *testing.T) {
	if busyWait > time.Millisecond {
		t.Fatalf("the programmed precision-spin window is %s", busyWait)
	}
	due := time.Now().Add(3 * time.Millisecond)
	waitUntil(due)
	if time.Now().Before(due) {
		t.Error("waitUntil returned before its deadline")
	}
	past := time.Now().Add(-time.Second)
	waitUntil(past)
}
