package runtime

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/wsconn"
)

// A signal raised while the event queue is full is not lost: the loop
// handles it after the event it takes next, once however often it was
// raised.
func TestWSSignalCoalescesAndIsNeverLost(t *testing.T) {
	t.Parallel()
	var got []string
	h := &wsHub{events: make(chan wsEvent, 1), hooks: &wsHooks{dispatched: func(ev wsEvent) {
		name := ev.Type
		if ev.Data != nil {
			name += ":" + *ev.Data
		}
		got = append(got, name)
	}}}
	pending := "index.md"
	h.events <- wsEvent{Type: "wake", Data: &pending}
	h.signal("access")
	h.signal("access")
	h.signal("other")
	if len(h.events) != 1 {
		t.Fatal("the signal blocked or replaced the queued event", len(h.events))
	}
	h.handle(<-h.events)
	if want := "wake:index.md signal:access signal:other"; strings.Join(got, " ") != want {
		t.Fatalf("handled %v, want %s", got, want)
	}
	// With room in the queue, a signal also wakes an idle loop; the wake-up
	// event itself reaches no handler.
	got = nil
	h.signal("access")
	ev := <-h.events
	if ev.Type != "signal" {
		t.Fatalf("%+v", ev)
	}
	h.handle(ev)
	h.handle(wsEvent{Type: "signal"})
	if strings.Join(got, " ") != "signal:access" {
		t.Fatal(got)
	}
	// Distinct pending names are bounded.
	for i := 0; i < 2*maxWSSignals; i++ {
		h.signal(fmt.Sprint("name-", i))
	}
	if n := len(h.takeSignals()); n != maxWSSignals {
		t.Fatal("pending names", n)
	}
}

func TestTokenBucketReserveRepaysDebt(t *testing.T) {
	t.Parallel()
	clock := new(docsTestClock)
	b := newTokenBucket(10, 2)
	b.now = clock.now
	if b.reserve(1) != 0 || b.reserve(1) != 0 {
		t.Fatal("the burst waited")
	}
	if w := b.reserve(1); w < 80*time.Millisecond || w > 110*time.Millisecond {
		t.Fatal("wait", w)
	}
	// A request larger than the burst waits for its whole debt.
	big := newTokenBucket(100, 10)
	big.now = clock.now
	if w := big.reserve(60); w < 490*time.Millisecond || w > 510*time.Millisecond {
		t.Fatal("wait", w)
	}
	if big.take(1) {
		t.Fatal("took from a bucket in debt")
	}
}

// TestTokenBucketRefillsOnTheWallClock: a token bucket's clock is time.Now
// unless a test drives it, and this test checks that default: a bucket on
// it refills as real time passes. A millisecond is a thousand tokens at a
// million a second, and a slower host only adds time. It waits for a
// refill, so it is serial (see TestMain).
func TestTokenBucketRefillsOnTheWallClock(t *testing.T) {
	b := newTokenBucket(1e6, 1)
	if !b.take(1) {
		t.Fatal("the burst was refused")
	}
	time.Sleep(time.Millisecond)
	if !b.take(1) {
		t.Fatal("a bucket on its default clock did not refill in a millisecond")
	}
}

// Public connections have their own slots: filling them leaves every
// Private slot, and Private connections never take a Public slot.
func TestWSPublicSlotsAreSeparate(t *testing.T) {
	t.Parallel()
	h := &wsHub{}
	h.enablePublicPools()
	h.publicStarts = newTokenBucket(1e6, 1e6)
	for i := 0; i < MaxWSPublicConnections; i++ {
		if !h.admit(true) {
			t.Fatal("public slot", i)
		}
	}
	if h.admit(true) {
		t.Fatal("admitted a public connection over its slots")
	}
	for i := 0; i < MaxWSConnections; i++ {
		if !h.admit(false) {
			t.Fatal("private slot", i)
		}
	}
	if h.admit(false) {
		t.Fatal("admitted a private connection over its slots")
	}
	h.releaseSlot(true)
	if !h.admit(true) || h.active != MaxWSConnections {
		t.Fatal("released public slot")
	}
}

// New Public connections are admitted at most 20 a second after a burst of
// 40, before the upgrade, while Private connections are not limited.
func TestWSPublicConnectionChurnLimit(t *testing.T) {
	t.Parallel()
	h := &wsHub{}
	h.enablePublicPools()
	clock := new(docsTestClock)
	h.publicStarts.now = clock.now
	admitted := 0
	for i := 0; i < 60; i++ {
		if h.admit(true) {
			admitted++
			h.releaseSlot(true)
		}
	}
	if admitted != 40 {
		t.Fatal("admitted", admitted)
	}
	for i := 0; i < 100; i++ {
		if !h.admit(false) {
			t.Fatal("private admission limited")
		}
		h.releaseSlot(false)
	}
	clock.add(160 * time.Millisecond)
	if !h.admit(true) {
		t.Fatal("no admission after the bucket refilled")
	}
}

// headerConn adds a request header to the handshake wsconn.Dial writes.
type headerConn struct {
	net.Conn
	header string
	sent   bool
}

func (c *headerConn) Write(b []byte) (int, error) {
	if !c.sent && c.header != "" {
		c.sent = true
		_, err := c.Conn.Write([]byte(strings.Replace(string(b), "\r\n\r\n", "\r\n"+c.header+"\r\n\r\n", 1)))
		return len(b), err
	}
	return c.Conn.Write(b)
}

// publicHub serves a hub with separate Public pools whose events go to
// dispatched instead of a JavaScript VM.
func publicHub(t *testing.T, hooks *wsHooks) (*wsHub, func(ctx context.Context, private bool) (*wsconn.Conn, error)) {
	t.Helper()
	h := &wsHub{conns: map[int64]*wsconn.Conn{}, events: make(chan wsEvent, wsEventQueue), stop: make(chan struct{}), hooks: hooks}
	h.budget.Lower(MaxWSQueuedBytesPerFlat)
	h.enablePublicPools()
	h.wg.Add(1)
	go h.loop()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.serve(w, r, r.URL.String(), requestHeaders(r))
	}))
	t.Cleanup(func() {
		h.shutdown(time.Time{})
		srv.Close()
	})
	addr := strings.TrimPrefix(srv.URL, "http://")
	dial := func(ctx context.Context, private bool) (*wsconn.Conn, error) {
		header := "X-Flats-Access: public"
		if private {
			header = "X-Flats-Access: private"
		}
		return wsconn.Dial(ctx, func(ctx context.Context) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			if err != nil {
				return nil, err
			}
			return &headerConn{Conn: c, header: header}, nil
		}, addr, "/ws")
	}
	return h, dial
}

// While Public connections fill their slots and flood frames at the
// ingress limits, a Private connection is admitted and each of its events
// is handled with at most one Public event ahead of it
// (docs-public-edit-technical-design.md 3.3).
func TestWSPublicFloodKeepsPrivateFirst(t *testing.T) {
	t.Parallel()
	var publicStarted atomic.Int64
	var seen sync.Map // private message -> public events started when it was posted
	worst := atomic.Int64{}
	privateHandled := make(chan struct{}, 64)
	hooks := &wsHooks{
		posted: func(ev *wsEvent) {
			if !ev.public && ev.Type == "message" {
				seen.Store(*ev.Data, publicStarted.Load())
			}
		},
		dispatched: func(ev wsEvent) {
			if ev.public {
				publicStarted.Add(1)
				time.Sleep(time.Millisecond) // a Public event being handled
				return
			}
			if ev.Type == "message" {
				at, _ := seen.Load(*ev.Data)
				if ahead := publicStarted.Load() - at.(int64); ahead > worst.Load() {
					worst.Store(ahead)
				}
				privateHandled <- struct{}{}
			}
		},
	}
	h, dial := publicHub(t, hooks)
	h.publicStarts = newTokenBucket(1e6, 1e6) // fill the slots at once
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var flood sync.WaitGroup
	stopFlood := make(chan struct{})
	for i := 0; i < MaxWSPublicConnections; i++ {
		c, err := dial(ctx, false)
		if err != nil {
			t.Fatal("public connection", i, err)
		}
		defer c.Close(1006, "")
		flood.Add(1)
		go func() {
			defer flood.Done()
			payload := []byte(strings.Repeat("x", 4096))
			for {
				select {
				case <-stopFlood:
					return
				default:
				}
				c.NetConn().SetWriteDeadline(time.Now().Add(time.Second))
				if c.WriteFrame(wsconn.OpText, payload) != nil {
					select {
					case <-stopFlood:
						return
					default:
						continue
					}
				}
			}
		}()
	}
	if _, err := dial(ctx, false); err == nil {
		t.Fatal("admitted a public connection over the slots")
	}
	member, err := dial(ctx, true)
	if err != nil {
		t.Fatal("private admission while public slots are full:", err)
	}
	defer member.Close(1006, "")
	for i := 0; i < 30; i++ {
		if err := member.WriteFrame(wsconn.OpText, []byte(fmt.Sprint("member-", i))); err != nil {
			t.Fatal(err)
		}
		select {
		case <-privateHandled:
		case <-ctx.Done():
			t.Fatal("private event not handled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stopFlood)
	if worst.Load() > 1 {
		t.Fatalf("a private event waited behind %d public events", worst.Load())
	}
	if publicStarted.Load() < 100 {
		t.Fatal("the public flood did not run", publicStarted.Load())
	}
}

// One Public connection's frames are paced by its own buckets: a burst of
// 40, then 20 a second; large frames by 256 KiB a second after 512 KiB.
// The buckets run on a clock that stands still unless the test moves it, so
// the wait the reader finds for each frame is exact. The reader also waits
// that long: no frame is handled sooner than its wait after it was found.
func TestWSPublicIngressPacesReaders(t *testing.T) {
	t.Parallel()
	clock := new(docsTestClock)
	var mu sync.Mutex
	var waits []time.Duration // of each frame, in the order of the frames
	var found, handled []time.Time
	hooks := &wsHooks{
		connClock: clock.now,
		paced: func(wait time.Duration) {
			mu.Lock()
			waits, found = append(waits, wait), append(found, time.Now())
			mu.Unlock()
		},
		dispatched: func(ev wsEvent) {
			if ev.Type == "message" {
				mu.Lock()
				handled = append(handled, time.Now())
				mu.Unlock()
			}
		},
	}
	_, dial := publicHub(t, hooks)
	ctx, cancel := context.WithDeadline(t.Context(), patience(t))
	defer cancel()
	c, err := dial(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(1006, "")
	// send writes n frames of size bytes, waits until the hub has handled
	// them and returns the waits their reader found.
	sent := 0
	send := func(n, size int) []time.Duration {
		t.Helper()
		frame := []byte(strings.Repeat("f", size))
		for range n {
			if err := c.WriteFrame(wsconn.OpText, frame); err != nil {
				t.Fatal(err)
			}
		}
		sent += n
		all := waitPatiently(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(handled) == sent
		})
		mu.Lock()
		defer mu.Unlock()
		if !all || len(waits) != sent {
			t.Fatalf("%d frames sent: %d handled, %d paced", sent, len(handled), len(waits))
		}
		for i := sent - n; i < sent; i++ {
			if after := handled[i].Sub(found[i]); after < waits[i] {
				t.Fatalf("frame %d was handled %v after its reader found a wait of %v", i+1, after, waits[i])
			}
		}
		return slices.Clone(waits[sent-n:])
	}
	// Nothing refills while the clock stands still: 40 frames pass at once,
	// and each later frame waits for one more token at 20 a second.
	want := make([]time.Duration, 42)
	want[40], want[41] = 50*time.Millisecond, 100*time.Millisecond
	if got := send(42, 1); !slices.Equal(got, want) {
		t.Fatalf("waits of 42 frames: %v, want a burst of 40, then 50ms more for each frame", got)
	}
	// A minute refills both buckets. 448 KiB fit the burst of 512 KiB; 128
	// KiB more overdraw it by 64 KiB, a quarter of a second at 256 KiB a
	// second.
	clock.add(time.Minute)
	if got := send(1, 448<<10); got[0] != 0 {
		t.Fatalf("a 448 KiB frame waited %v within the burst of 512 KiB", got[0])
	}
	if got := send(1, 128<<10); got[0] != 250*time.Millisecond {
		t.Fatalf("a 128 KiB frame after 448 KiB waited %v, want 250ms", got[0])
	}
}

// A request VM's __flats_docsSignal reaches websocket.signal in the
// WebSocket VM; a module asks for separate Public pools with
// websocket.publicPools, and Public connections then use them.
func TestWSDocsSignalAndPublicPools(t *testing.T) {
	t.Parallel()
	code := `const sockets = new Set();
export default {
 fetch() { globalThis.__flats_docsSignal("access"); return new Response("raised"); },
 websocket: {
  publicPools: true,
  open(ws) { sockets.add(ws); ws.send("open " + ws.headers.get("x-flats-access")); },
  close(ws) { sockets.delete(ws); },
  signal(name) { for (const ws of sockets) ws.send("signal " + name); },
 }};`
	f := mustStart(t, newManager(t), "docs-signal", map[string]string{"index.js": code}, "index.js", nil)
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dial := func(access string) *wsconn.Conn {
		c, err := wsconn.Dial(ctx, func(ctx context.Context) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			return &headerConn{Conn: c, header: "X-Flats-Access: " + access}, err
		}, addr, "/")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(1006, "") })
		c.NetConn().SetDeadline(time.Now().Add(10 * time.Second))
		return c
	}
	member, visitor := dial("private"), dial("public")
	for c, want := range map[*wsconn.Conn]string{member: "open private", visitor: "open public"} {
		if got, err := c.ReadMessage(MaxWSMessage); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if r := f.get(t, "/"); r.body != "raised" {
		t.Fatal(r)
	}
	for _, c := range []*wsconn.Conn{member, visitor} {
		if got, err := c.ReadMessage(MaxWSMessage); err != nil || got != "signal access" {
			t.Fatal(got, err)
		}
	}
}

// A module without publicPools keeps one pool for every connection.
func TestWSPublicPoolsAreOptIn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tc := range []struct {
		code string
		want bool
	}{
		{`export default {websocket: {open() {}}};`, false},
		{`export default {websocket: {publicPools: true, open() {}}};`, true},
	} {
		writeFiles(t, dir, map[string]string{"index.js": tc.code})
		w := &worker{spec: workerSpec{Dir: dir, Entry: "index.js", DataDir: t.TempDir()}, log: newChildLog(io.Discard)}
		w.data = newDataStore(w.spec.DataDir)
		if err := w.init(); err != nil {
			t.Fatal(err)
		}
		got := w.js.wsHub.publicPools
		w.eng.close()
		w.data.Close()
		if got != tc.want {
			t.Fatalf("%s: publicPools %v", tc.code, got)
		}
	}
}
