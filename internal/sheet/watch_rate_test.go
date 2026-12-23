package sheet

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// startClock steps the Public start limit and the watch rate of Public
// connections (section 12.3): the clock stands still until advanced, and
// each pause is announced on held and ends when the test sends on retry.
type startClock struct {
	mu          sync.Mutex
	now         time.Time
	held, retry chan struct{}
	pauses      atomic.Int64
}

func stepStarts(t *testing.T) *startClock {
	c := &startClock{now: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC), held: make(chan struct{}), retry: make(chan struct{})}
	realNow, realPause := publicStartNow, publicStartPause
	publicStartNow = func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.now
	}
	publicStartPause = func(ctx context.Context) bool {
		c.pauses.Add(1)
		select {
		case c.held <- struct{}{}:
		case <-ctx.Done():
			return false
		}
		select {
		case <-c.retry:
			return true
		case <-ctx.Done():
			return false
		}
	}
	t.Cleanup(func() { publicStartNow, publicStartPause = realNow, realPause })
	return c
}

func (c *startClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// starts returns the Public starts the sheet counts in its current second.
func starts(e *env) []time.Time {
	h := e.in.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

// asked returns the watches that the reader of the sheet's one connection
// has queued.
func asked(e *env) int64 {
	h := e.in.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.conns {
		return c.asked.Load()
	}
	return 0
}

// TestPublicCachedSnapshotTakesNoStart takes the eight Public starts of a
// second with uncached watches, the last of which leaves its snapshot in
// the cache. Sixteen more viewers then get that snapshot in the same
// second: a watch the cache answers takes no start.
func TestPublicCachedSnapshotTakesNoStart(t *testing.T) {
	clock := stepStarts(t)
	e := start(t)
	e.mustAgent(`{"ops":[{"op":"add_tab","name":"Other"},{"op":"write","tab":"Sheet1","at":"A1","rows":[["kept"]]}]}`)
	tab := e.tabID("Sheet1")
	s := serve(e)
	for i := range publicStartsPerS {
		// An edit drops what the cache keeps, so each watch takes a start.
		e.mustAgent(jsonf(`{"ops":[{"op":"write","tab":"Other","at":"A1","rows":[[%d]]}]}`, i))
		v := s.dial("public", helloV1)
		v.next("welcome")
		v.watch(1, tab)
	}
	if n := len(starts(e)); n != publicStartsPerS {
		t.Fatalf("the uncached watches took %d starts", n)
	}
	cachedEntry(t, e, publicKey(e, tab))
	for i := range 16 {
		v := s.dial("public", helloV1)
		v.next("welcome")
		if head, cells := v.watch(1, tab); head["seq"] != jsonf("%d", e.seq()) || len(cells) != 1 {
			t.Fatalf("viewer %d got seq %v and %d cells", i, head["seq"], len(cells))
		}
	}
	if n := clock.pauses.Load(); n != 0 {
		t.Fatalf("watches the cache answers paused %d times", n)
	}
}

// TestPublicWatchRatePerConnection lets a Public connection act on four
// watches at one instant. Its fifth waits, without a refusal, while
// another Public connection's four watches go through. A quarter second
// later it still waits, and half a second later it is served. A Private
// connection has no such rate. The burst of 4 and the rate of 2 a second
// (section 12.3) are written out, so that a change of either fails here.
func TestPublicWatchRatePerConnection(t *testing.T) {
	clock := stepStarts(t)
	e := start(t)
	e.mustAgent(`{"ops":[{"op":"add_tab","name":"Two"},{"op":"write","tab":"Sheet1","at":"A1","rows":[["one"]]},{"op":"write","tab":"Two","at":"A1","rows":[["two"]]}]}`)
	tabs := []TabID{e.tabID("Sheet1"), e.tabID("Two")}
	s := serve(e)
	// Both tabs are cached, so no watch below needs a start.
	warm := s.dial("public", helloV1)
	warm.next("welcome")
	for i, tab := range tabs {
		warm.watch(i+1, tab)
		cachedEntry(t, e, publicKey(e, tab))
	}
	v := s.dial("public", helloV1)
	v.next("welcome")
	for g := 1; g <= 4; g++ {
		if head, _ := v.watch(g, tabs[g%2]); head["generation"] != float64(g) {
			t.Fatalf("watch %d: head %v", g, head)
		}
	}
	v.send(watchJSON(5, tabs[0]))
	within(t, "holding the fifth watch at the same instant", clock.held)

	w := s.dial("public", helloV1)
	w.next("welcome")
	for g := 1; g <= 4; g++ {
		if head, _ := w.watch(g, tabs[g%2]); head["generation"] != float64(g) {
			t.Fatalf("another connection's watch %d: head %v", g, head)
		}
	}
	person := s.dial("private", helloAnn)
	person.next("welcome")
	for g := 1; g <= 20; g++ {
		if head, _ := person.watch(g, tabs[g%2]); head["generation"] != float64(g) {
			t.Fatalf("a Private watch %d: head %v", g, head)
		}
	}
	if n := clock.pauses.Load(); n != 1 {
		t.Fatalf("the watches paused %d times", n)
	}

	clock.advance(250 * time.Millisecond)
	clock.retry <- struct{}{}
	within(t, "holding the fifth watch a quarter second later", clock.held)
	clock.advance(250 * time.Millisecond)
	clock.retry <- struct{}{}
	if head, _ := v.tab(); head["generation"] != 5.0 || head["tab"] != float64(tabs[0]) {
		t.Fatalf("the fifth watch got the head %v", head)
	}
	// The connection over its rate is still open and was refused nothing.
	v.barrier(tabs[0])
	if n := v.count("fatal", nil); n != 0 {
		t.Fatalf("the connection over its rate got %d fatal frames", n)
	}
}

// TestSupersededWatchIsSkipped holds the pump while the client queues five
// watches. Only the last is served: one capture and one head, under its
// generation, on either access class.
func TestSupersededWatchIsSkipped(t *testing.T) {
	for _, route := range []string{"private", "public"} {
		t.Run(route, func(t *testing.T) {
			e := start(t)
			e.mustAgent(`{"ops":[{"op":"write","tab":"Sheet1","at":"A1","rows":[["last"]]}]}`)
			tab := e.tabID("Sheet1")
			s := serve(e)
			held, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			var captured atomic.Int64
			hook := func(in *Instance, step string) {
				if in != e.in {
					return
				}
				switch step {
				case "pump":
					once.Do(func() {
						close(held)
						<-release
					})
				case "snapshot_captured":
					captured.Add(1)
				}
			}
			probes.Store(&hook)
			t.Cleanup(func() { probes.Store(nil) })
			hello := helloV1
			if route == "private" {
				hello = helloAnn
			}
			c := s.dial(route, hello)
			c.next("welcome")
			for g := 1; g <= 5; g++ {
				c.send(watchJSON(g, tab))
			}
			within(t, "the pump taking the first watch", held)
			until(t, "the reader queuing five watches", func() bool { return asked(e) == 5 })
			close(release)
			if head, cells := c.tab(); head["generation"] != 5.0 || len(cells) != 1 {
				t.Fatalf("the first head has generation %v and %d cells", head["generation"], len(cells))
			}
			c.barrier(tab)
			if heads, n := c.count("tab_head", nil), captured.Load(); heads != 1 || n != 1 {
				t.Fatalf("five queued watches gave %d heads and %d captures", heads, n)
			}
		})
	}
}
