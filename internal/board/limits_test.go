package board

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/board/engine"
	"github.com/gosuda/flats/internal/board/model"
	"github.com/gosuda/flats/internal/wsconn"
)

// noisyPNG is a w×h PNG that does not compress, distinct per seed.
func noisyPNG(t *testing.T, w, h, seed int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	x := uint32(seed*2654435761 + 7)
	for i := range img.Pix {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		img.Pix[i] = byte(x)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func riffChunk(tag string, body []byte) []byte {
	out := append([]byte(tag), binary.LittleEndian.AppendUint32(nil, uint32(len(body)))...)
	out = append(out, body...)
	if len(body)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

func riff(chunks ...[]byte) []byte {
	body := []byte("WEBP")
	for _, c := range chunks {
		body = append(body, c...)
	}
	return append(append([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(len(body)))...), body...)
}

func vp8x(flags byte, w, h int) []byte {
	return riffChunk("VP8X", []byte{flags, 0, 0, 0, byte(w - 1), byte((w - 1) >> 8), byte((w - 1) >> 16),
		byte(h - 1), byte((h - 1) >> 8), byte((h - 1) >> 16)})
}

// A WebP whose first VP8X declares 46,340² pixels with alpha and whose
// second declares 1×1 would make the decoder allocate 2 GB for alpha if the
// walk accepted the last header.
func TestWebPConflictingHeadersAreRefusedBeforeDecoding(t *testing.T) {
	bomb := riff(vp8x(0x10, 46340, 46340), riffChunk("ALPH", []byte{0}), vp8x(0, 1, 1))
	if len(bomb) != 58 {
		t.Fatalf("bomb is %d bytes", len(bomb))
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := CheckImage(bomb, 1<<20)
	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<20 {
		t.Fatalf("checking the bomb allocated %d bytes", grew)
	}
	if err == nil || !strings.Contains(err.Error(), "more than one VP8X") {
		t.Fatalf("bomb: %v", err)
	}
	// The image chunk the decoder stops at must match the VP8X canvas.
	vp8l := riffChunk("VP8L", []byte{0x2f, 0xff, 0xff, 0xff, 0x0f})
	if _, err := CheckImage(riff(vp8x(0, 1, 1), vp8l), 1<<20); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("VP8X 1×1 with a large VP8L: %v", err)
	}
	if _, err := CheckImage(stillWebP, 1<<20); err != nil {
		t.Fatalf("still WebP: %v", err)
	}
}

// Replies to a client that sends faster than it reads go through the queue
// cap. Here a large snapshot keeps the socket's in-flight bytes above the
// feed threshold, so the pump waits while rate-limit rejections pile up:
// the socket is closed instead of the queue growing. Only the queue cap may
// close the socket, however slow the host: the write timeout outlasts the
// test (TestAStalledSocketIsDroppedAfterTheWriteTimeout covers it), and the
// flood is bounded in frames and paced by the server's answers, not by time.
func TestRepliesToASlowReaderStayWithinTheQueueCap(t *testing.T) {
	b := newTB(t)
	b.in.writeTimeout = time.Hour
	fillBoard(t, b, 2000, 4000) // about 8 MB of snapshot
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	c.gate.Lock() // the client stops reading after the welcome
	defer c.gate.Unlock()
	c.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}, "editor": "flood"})
	var sc *conn
	waitFor(t, "the flooding socket did not register", func() bool {
		for _, o := range b.in.hub.list() {
			if o.key == "browser:flood" {
				sc = o
			}
		}
		return sc != nil
	})
	msg, _ := json.Marshal(map[string]any{"t": "ops", "n": 1, "ops": []any{}})
	done := func() bool {
		select {
		case <-sc.ws.Done():
			return true
		default:
			return false
		}
	}
	// The client's own writes keep the 10-second deadline. So that they
	// never wait for socket buffers, however slow the server is, the client
	// stays at most 1,024 frames ahead of the frames the server has
	// answered. The answer counters are host-wide, so the pacing assumes
	// that no other board test answers batches during the flood, which
	// holds while the board tests do not run in parallel.
	answered := func() int64 { return hostStats.retried.Load() + hostStats.applied.Load() + hostStats.rejected.Load() }
	base := answered()
	var maxQueued, maxFlight, maxHeld int64
	end := patientUntil(t)
	for i := 0; i < 400_000 && !done(); i++ {
		for int64(i) > answered()-base+1024 && !done() {
			time.Sleep(time.Millisecond)
			if time.Now().After(end) {
				patienceRanOut(t)
				t.Fatalf("the server answered %d of %d frames and no more", answered()-base, i)
			}
		}
		if c.ws.WriteFrame(wsconn.OpText, msg) != nil {
			break
		}
		if i%64 == 0 {
			sc.mu.Lock()
			flight := sc.ws.Budget().Used()
			maxQueued = max(maxQueued, sc.qBytes)
			maxFlight = max(maxFlight, flight)
			maxHeld = max(maxHeld, sc.qBytes+sc.hand+flight)
			sc.mu.Unlock()
		}
	}
	t.Logf("maxQueued %d, maxFlight %d, maxHeld %d, cap %d", maxQueued, maxFlight, maxHeld, b.in.privateQueue)
	if maxFlight < feedBelow {
		t.Fatalf("at most %d bytes were in flight: the socket did not stall", maxFlight)
	}
	if maxQueued > b.in.privateQueue {
		t.Fatalf("the queue reached %d bytes, over the cap of %d", maxQueued, b.in.privateQueue)
	}
	// The Private cap counts the queued bytes, what the pump holds and the
	// bytes in flight, and the three stay within it together: the next
	// snapshot part waits for room before it is encoded.
	if maxHeld > b.in.privateQueue {
		t.Fatalf("queued, held and in-flight bytes reached %d, over the cap of %d", maxHeld, b.in.privateQueue)
	}
	waitFor(t, "the socket over its queue cap stayed open", done)
	if code, reason := sc.ws.CloseStatus(); code != 1008 {
		t.Fatalf("closed with %d %q", code, reason)
	}
}

// onBoard reports whether c is a socket of b.
func onBoard(b *tb, c *conn) bool { return c.in == b.in }

// pauseOnWelcome says hello for c and holds the pump on the first frame of
// b's socket, the welcome. It returns the socket once the apply loop has
// queued its snapshot job behind the welcome, and free, which lets the pump
// go on.
func pauseOnWelcome(t *testing.T, b *tb, c *client) (sc *conn, free func()) {
	t.Helper()
	welcome, release := make(chan *conn), make(chan struct{})
	var once, releaseOnce sync.Once
	hook := func(o *conn, m outMsg) {
		if !onBoard(b, o) || m.snap != nil {
			return
		}
		once.Do(func() {
			welcome <- o
			<-release
		})
	}
	pumpHook.Store(&hook)
	free = func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		pumpHook.Store(nil)
		free()
	})
	c.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}, "editor": "parts"})
	sc = await(t, "the pump sent no welcome", welcome)
	waitFor(t, "no snapshot job was queued behind the welcome", func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return sc.snaps == 1
	})
	return sc, free
}

// A Private snapshot part counts toward the cap from its reservation until
// the socket holds it.
func TestASnapshotPartCountsUntilTheSocketHoldsIt(t *testing.T) {
	b := newTB(t)
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 500, 4000) // about 2 MB, four parts
	b.in.privateQueue = 768 << 10
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	c.gate.Lock()
	var unlock sync.Once
	t.Cleanup(func() { unlock.Do(c.gate.Unlock) })
	// The socket comes from the hook: the pump can encode the first part
	// before the apply loop has registered the socket.
	type heldPart struct {
		c *conn
		n int64
	}
	held, release := make(chan heldPart), make(chan struct{})
	var once, releaseOnce sync.Once
	hook := func(o *conn, m outMsg) {
		if !onBoard(b, o) || m.snap == nil {
			return
		}
		once.Do(func() {
			held <- heldPart{o, int64(len(m.frame))}
			<-release
		})
	}
	pumpHook.Store(&hook)
	t.Cleanup(func() {
		pumpHook.Store(nil)
		releaseOnce.Do(func() { close(release) })
	})
	c.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}, "editor": "parts"})
	p := await(t, "the pump encoded no part", held)
	sc, n := p.c, p.n
	if q, h, u := heldCounts(sc); h != n || q+h+u > b.in.privateQueue {
		t.Fatalf("a %d-byte part: queued %d, held %d, in flight %d, cap %d", n, q, h, u, b.in.privateQueue)
	}
	// About 378 KB: it fits beside what is queued and in flight, not beside
	// the part as well.
	stickyDelta(t, b, 1, 100, 3400)
	if g := sc.currentGen(); g != 1 {
		t.Fatalf("generation %d: a delta passed the cap while the pump held a %d-byte part", g, n)
	}
	releaseOnce.Do(func() { close(release) })
	unlock.Do(c.gate.Unlock)
	if r := c.expect("resync"); r["gen"] != 1.0 {
		t.Fatalf("resync %v", r)
	}
	readSnapshot(t, c, 1)
	waitFor(t, "the socket's queue did not drain", func() bool { q, h, _ := heldCounts(sc); return q == 0 && h == 0 })
}

// A part that can never fit beside the frames queued behind it, none of
// them deltas, closes the socket with 1008 before it is encoded.
func TestASnapshotPartThatCannotFitClosesTheSocket(t *testing.T) {
	b := newTB(t)
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 200, 4000)
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	c.gate.Lock()
	defer c.gate.Unlock()
	sc, free := pauseOnWelcome(t, b, c)
	var parts atomic.Int32
	count := func(o *conn, m outMsg) {
		if o == sc && m.snap != nil {
			parts.Add(1)
		}
	}
	// Behind the snapshot job, frames that leave less than one part of room
	// under the cap: 15 frames of 256 KiB, 3.75 MiB of 4 MiB.
	pad, _ := json.Marshal(map[string]any{"t": "pad", "p": strings.Repeat("x", 256<<10-len(`{"p":"","t":"pad"}`))})
	for i := 0; i < 15; i++ {
		if !sc.enqueue(pad) {
			t.Fatalf("frame %d was refused", i)
		}
	}
	pumpHook.Store(&count)
	free()
	// No delta is queued, so the socket closes without a resync, which
	// would move the generation first.
	for end := patientUntil(t); ; time.Sleep(time.Millisecond) {
		if g := sc.currentGen(); g != 0 {
			t.Fatalf("generation %d: the socket was switched to a snapshot with no delta queued", g)
		}
		if code, _ := sc.ws.CloseStatus(); code != 0 {
			break
		}
		if time.Now().After(end) {
			patienceRanOut(t)
			t.Fatal("the socket stayed open")
		}
	}
	if code, why := sc.ws.CloseStatus(); code != 1008 || why != "too far behind; reconnect" {
		t.Fatalf("closed with %d %q", code, why)
	}
	if p := parts.Load(); p != 0 {
		t.Fatalf("%d parts were encoded", p)
	}
}

// A part with no room waits for the bytes in flight to drain, holding
// nothing meanwhile, and goes once the client reads.
func TestASnapshotPartWaitsForRoom(t *testing.T) {
	b := newTB(t)
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 500, 4000) // about 2 MB, four parts
	b.in.privateQueue = 600 << 10
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	c.gate.Lock()
	var unlock sync.Once
	t.Cleanup(func() { unlock.Do(c.gate.Unlock) })
	type wait struct {
		c       *conn
		q, h, u int64
	}
	waiting := make(chan wait, 1)
	var once sync.Once
	room := func(o *conn) {
		if !onBoard(b, o) {
			return
		}
		once.Do(func() {
			q, h, u := heldCounts(o)
			waiting <- wait{o, q, h, u}
		})
	}
	roomHook.Store(&room)
	var over atomic.Int64
	part := func(o *conn, m outMsg) {
		if q, h, u := heldCounts(o); onBoard(b, o) && m.snap != nil && q+h+u > o.in.privateQueue {
			over.Store(q + h + u)
		}
	}
	pumpHook.Store(&part)
	t.Cleanup(func() {
		roomHook.Store(nil)
		pumpHook.Store(nil)
	})
	c.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}, "editor": "parts"})
	w := await(t, "no part waited for room: the socket did not stall", waiting)
	if w.h != 0 || w.q+w.u > b.in.privateQueue || w.q+w.u+maxServerFrame <= b.in.privateQueue {
		t.Fatalf("waiting with queued %d, held %d, in flight %d, cap %d", w.q, w.h, w.u, b.in.privateQueue)
	}
	unlock.Do(c.gate.Unlock)
	c.expect("welcome")
	readSnapshot(t, c, 0)
	if v := over.Load(); v != 0 {
		t.Fatalf("a part was handed with %d bytes held, over the cap", v)
	}
	if code, why := w.c.ws.CloseStatus(); code != 0 {
		t.Fatalf("closed with %d %q", code, why)
	}
}

// Deltas queued behind a snapshot job that leave its part no room switch
// the socket to a newer snapshot, as a delta over the cap does, and the
// part waiting for room is abandoned. The deltas are queued straight onto
// the socket while the pump is held, so the client, silent since its
// hello, waits for no commit, and the newer snapshot is only the board,
// about 200 KB in one part.
func TestDeltasBehindASnapshotPartResync(t *testing.T) {
	b := newTB(t)
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 50, 4000)
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	sc, free := pauseOnWelcome(t, b, c)
	// Eight deltas of 480 KB, 3.84 MB of 4 MiB: less than one part of room
	// left.
	for n := int64(1); n <= 8; n++ {
		d, _ := json.Marshal(map[string]any{"t": "delta", "gen": 0, "seq": 1000 + n, "pad": strings.Repeat("x", 480_000)})
		if turn := sc.enqueueDelta(1000+n, [][]byte{d}); turn != deltaQueued {
			t.Fatalf("delta %d: turn %d", n, turn)
		}
	}
	if q, _, _ := heldCounts(sc); sc.currentGen() != 0 || q+maxServerFrame <= sc.in.privateQueue {
		t.Fatalf("generation %d, %d bytes queued", sc.currentGen(), q)
	}
	free()
	for end := patientUntil(t); sc.currentGen() == 0; time.Sleep(time.Millisecond) {
		if code, why := sc.ws.CloseStatus(); code != 0 {
			t.Fatalf("closed with %d %q", code, why)
		}
		if time.Now().After(end) {
			patienceRanOut(t)
			t.Fatal("no resync")
		}
	}
	if r := c.expect("resync"); r["gen"] != 1.0 {
		t.Fatalf("resync %v", r)
	}
	readSnapshot(t, c, 1)
	for _, m := range c.backlog {
		if m["t"] == "delta" || m["t"] == "delta_part" {
			t.Fatalf("a dropped delta was sent: %v", m["seq"])
		}
		if m["t"] == "snapshot" && m["gen"] == 0.0 {
			t.Fatalf("a part of the abandoned snapshot was sent: %v of %v", m["part"], m["parts"])
		}
	}
	if code, why := sc.ws.CloseStatus(); code != 0 {
		t.Fatalf("closed with %d %q", code, why)
	}
}

// When a delta's resync switches the socket after its part found no room
// and before the part asks for a resync itself, the part asks for none:
// the client gets one resync and the snapshot of that generation.
func TestAPartAsksForNoResyncAfterADeltasResync(t *testing.T) {
	b := newTB(t)
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 200, 4000)
	b.in.privateQueue = 1 << 20
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	sc, free := pauseOnWelcome(t, b, c)
	// Two deltas of about 300 KB: less than one part of room under 1 MiB.
	stickyDelta(t, b, 1, 80, 3400)
	stickyDelta(t, b, 2, 80, 3400)
	if q, _, _ := heldCounts(sc); q+maxServerFrame <= sc.in.privateQueue {
		t.Fatalf("%d bytes queued leave room for a part", q)
	}
	noRoom, resume := make(chan struct{}), make(chan struct{})
	var once, resumeOnce sync.Once
	room := func(o *conn) {
		if o != sc {
			return
		}
		once.Do(func() {
			noRoom <- struct{}{}
			<-resume
		})
	}
	roomHook.Store(&room)
	t.Cleanup(func() {
		roomHook.Store(nil)
		resumeOnce.Do(func() { close(resume) })
	})
	free()
	await(t, "the part found room", noRoom)
	// The pump has decided to ask for a resync and waits here. A delta of
	// about 795 KB, over the cap, switches the socket first.
	stickyDelta(t, b, 3, 200, 3400)
	if g := sc.currentGen(); g != 1 {
		t.Fatalf("generation %d after a delta over the cap", g)
	}
	resumeOnce.Do(func() { close(resume) })
	if r := c.expect("resync"); r["gen"] != 1.0 {
		t.Fatalf("resync %v", r)
	}
	readSnapshot(t, c, 1)
	if g := sc.currentGen(); g != 1 {
		t.Fatalf("generation %d: the part switched the socket again", g)
	}
}

// A closing socket is not switched to a snapshot (resync), so deltas
// queued behind its snapshot that leave the part no room stay: the part
// goes past the cap, and the pump hands the socket the rest of the
// snapshot and every queued frame in order, the fatal frame last, then
// closes it normally with nothing left. The test checks what the pump
// hands over, through pumpHook, and not what the client reads: delivery
// after the close began is bounded by the socket's close grace, which the
// test does not control. The client keeps reading meanwhile, so the bytes
// in flight drain.
func TestAClosingSocketSendsItsQueueBehindASnapshotPart(t *testing.T) {
	b := newTB(t)
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 200, 4000) // two parts
	b.in.privateQueue = 1 << 20
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	sc, free := pauseOnWelcome(t, b, c)
	// Two deltas of about 300 KB: less than one part of room under 1 MiB.
	stickyDelta(t, b, 1, 80, 3400)
	stickyDelta(t, b, 2, 80, 3400)
	sc.fatal(FatalDeleted)
	if q, _, _ := heldCounts(sc); q+maxServerFrame <= sc.in.privateQueue {
		t.Fatalf("%d bytes queued leave room for a part", q)
	}
	var mu sync.Mutex
	var handed []string
	parts := 0
	record := func(o *conn, m outMsg) {
		if o != sc {
			return
		}
		kind := "other"
		switch {
		case m.snap != nil:
			var gen, seq, part, n int
			fmt.Sscanf(string(m.frame[:min(len(m.frame), 100)]), `{"t":"snapshot","gen":%d,"seq":%d,"part":%d,"parts":%d`, &gen, &seq, &part, &n)
			kind = fmt.Sprintf("snapshot %d/%d gen %d", part, n, gen)
			mu.Lock()
			parts = n
			mu.Unlock()
		case m.kind == frameDelta:
			if m.seq == 0 {
				return // a delta_part before the last one
			}
			kind = "delta"
		default:
			var f map[string]any
			if json.Unmarshal(m.frame, &f) == nil && f["t"] == "fatal" {
				kind = fmt.Sprintf("fatal %v", f["code"])
			}
		}
		mu.Lock()
		handed = append(handed, kind)
		mu.Unlock()
	}
	pumpHook.Store(&record)
	free()
	waitFor(t, "the socket stayed open", func() bool { code, _ := sc.ws.CloseStatus(); return code != 0 })
	// The pump closes with 1000 only once it has handed its whole queue to
	// the socket; a frame the socket refused would have stopped it first.
	if code, why := sc.ws.CloseStatus(); code != 1000 || why != "" || sc.currentGen() != 0 {
		t.Fatalf("closed with %d %q at generation %d", code, why, sc.currentGen())
	}
	if q, h, _ := heldCounts(sc); q != 0 || h != 0 {
		t.Fatalf("closed with %d bytes queued and %d held", q, h)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{}
	for i := 1; i <= parts; i++ {
		want = append(want, fmt.Sprintf("snapshot %d/%d gen 0", i, parts))
	}
	want = append(want, "delta", "delta", "fatal "+FatalDeleted)
	if parts == 0 || !slices.Equal(handed, want) {
		t.Fatalf("the pump handed %v, want %v", handed, want)
	}
}

// A delta over the cap while a snapshot job is queued closes the socket
// with 1008: a snapshot is already pending (6).
func TestADeltaOverTheCapWithASnapshotQueuedCloses(t *testing.T) {
	b := newTB(t)
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 50, 4000)
	b.in.privateQueue = 256 << 10
	c, err := dial(t, b.priv, origin(b.priv))
	if err != nil {
		t.Fatal(err)
	}
	c.gate.Lock()
	defer c.gate.Unlock()
	sc, free := pauseOnWelcome(t, b, c)
	stickyDelta(t, b, 1, 100, 3400) // 378 KB, over the 256 KiB cap
	free()
	if code, why := sc.ws.CloseStatus(); code != 1008 || why != "too far behind; reconnect" || sc.currentGen() != 0 {
		t.Fatalf("closed with %d %q at generation %d", code, why, sc.currentGen())
	}
}

func TestPartRoom(t *testing.T) {
	const f = maxServerFrame
	for _, tc := range []struct {
		queued, inFlight, limit int64
		fits, never             bool
	}{
		{0, 0, 4 << 20, true, false},
		{0, 4<<20 - f, 4 << 20, true, false},
		{0, 4<<20 - f + 1, 4 << 20, false, false}, // waits for the bytes in flight
		{4<<20 - f, 0, 4 << 20, true, false},
		{4<<20 - f, 1, 4 << 20, false, false},
		{4<<20 - f + 1, 0, 4 << 20, false, true}, // the queue alone leaves no room
		{0, 0, 256 << 10, true, false},           // a cap below one frame: nothing queued
		{0, 1 << 20, 256 << 10, true, false},
		{1, 0, 256 << 10, false, true},
	} {
		fits, never := partRoom(tc.queued, tc.inFlight, tc.limit)
		if fits != tc.fits || never != tc.never {
			t.Errorf("partRoom(%d, %d, %d) = %v, %v", tc.queued, tc.inFlight, tc.limit, fits, never)
		}
	}
}

// A part larger than the frame it reserved must fit beside the bytes
// queued and in flight, or, under a cap below one frame, have nothing
// queued behind it.
func TestHoldPartChecksAnOversizedPart(t *testing.T) {
	b := newTB(t)
	c := &conn{in: b.in, ws: stalledWS(t), wake: make(chan struct{}, 1)}
	limit := b.in.privateQueue
	n := int64(maxServerFrame + 200)
	for _, tc := range []struct {
		limit, queued, part int64
		ok                  bool
	}{
		{limit, limit - n, n, true},
		{limit, limit - n + 1, n, false},
		{limit, limit, maxServerFrame, true}, // within its reservation
		{256 << 10, 0, n, true},
		{256 << 10, 1, n, false},
	} {
		b.in.privateQueue = tc.limit
		c.qBytes = tc.queued
		if ok := c.holdPart(tc.part); ok != tc.ok || c.hand != tc.part {
			t.Errorf("holdPart(%d) with %d queued under %d: %v, hand %d", tc.part, tc.queued, tc.limit, ok, c.hand)
		}
	}
	b.in.privateQueue = limit
}

// reservePart's turns, on a socket built in the test whose writer finishes
// no frame, so the bytes in flight stay as sent. A part reserves a whole
// frame in hand when it may be encoded; it waits, holding nothing, for room
// that can come or for the bytes in flight to fall below feedBelow; a
// closing socket waits for room that can come and otherwise takes its
// part; with no room ever, deltas behind the part switch the socket to a
// snapshot, and any other queue, or an overflowed socket, closes it after
// one round. roomHook counts the rounds that wait; a case that waits ends
// when the test moves the generation.
func TestReservePartReservesWaitsOrStops(t *testing.T) {
	b := newTB(t)
	limit := b.in.privateQueue
	noRoom := limit - maxServerFrame + 1
	for _, tc := range []struct {
		name                       string
		queued, inFlight           int64
		delta, closing, overflowed bool
		rounds                     int // rounds that wait before it returns; -1: until the generation moves
		turn                       partTurn
		hand                       int64
		code                       int
	}{
		{"room", 0, 0, false, false, false, 0, partReserved, maxServerFrame, 0},
		{"bytes in flight", 0, feedBelow + 100<<10, false, false, false, -1, partAbandoned, 0, 0},
		{"room to come", limit - maxServerFrame - 100<<10, 500 << 10, false, false, false, -1, partAbandoned, 0, 0},
		{"closing, room to come", limit - maxServerFrame - 100<<10, 500 << 10, false, true, false, -1, partAbandoned, 0, 0},
		{"closing, no room", noRoom, 0, true, true, false, 0, partReserved, maxServerFrame, 0},
		{"no room, deltas", noRoom, 0, true, false, false, 1, partAbandoned, 0, 0},
		{"no room, no delta", noRoom, 0, false, false, false, 1, partStopped, 0, 1008},
		{"overflowed, no room, deltas", noRoom, 0, true, false, true, 1, partStopped, 0, 1008},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := frameOther
			if tc.delta {
				kind = frameDelta
			}
			c := &conn{in: b.in, ws: stalledWS(t), wake: make(chan struct{}, 1), closing: tc.closing, overflowed: tc.overflowed,
				q: []outMsg{{frame: []byte(`{"t":"x"}`), kind: kind}}, qBytes: tc.queued}
			if tc.inFlight > 0 {
				if err := c.ws.Send(strings.Repeat("x", int(tc.inFlight))); err != nil {
					t.Fatal(err)
				}
			}
			var rounds atomic.Int32
			firstHand := make(chan int64, 1)
			waited := make(chan struct{}, 1)
			hook := func(o *conn) {
				if o != c {
					return
				}
				if rounds.Add(1) == 1 {
					_, h, _ := heldCounts(o)
					firstHand <- h
				}
				select {
				case waited <- struct{}{}:
				default:
				}
			}
			roomHook.Store(&hook)
			moveGen := func() {
				c.mu.Lock()
				c.gen++
				c.mu.Unlock()
			}
			// Cleanups run last first: end any wait, then the hook.
			t.Cleanup(func() { roomHook.Store(nil) })
			t.Cleanup(moveGen)
			done := make(chan partTurn, 1)
			go func() { done <- c.reservePart(0) }()
			var turn partTurn
			moved := false
			timeout := time.After(time.Until(patientUntil(t)))
		wait:
			for {
				select {
				case turn = <-done:
					break wait
				case <-waited:
					n := int(rounds.Load())
					if tc.rounds >= 0 && n > tc.rounds {
						t.Fatalf("waited %d rounds, want %d", n, tc.rounds)
					}
					if tc.rounds < 0 && !moved {
						if h := <-firstHand; h != 0 {
							t.Fatalf("waiting with %d bytes held", h)
						}
						moved = true
						moveGen()
					}
				case <-timeout:
					patienceRanOut(t)
					t.Fatalf("reservePart did not return, %d rounds", rounds.Load())
				}
			}
			if tc.rounds < 0 && !moved {
				t.Fatalf("turn %d without waiting, %d bytes in flight, %d queued", turn, c.ws.Budget().Used(), tc.queued)
			}
			if n := int(rounds.Load()); tc.rounds >= 0 && n != tc.rounds {
				t.Fatalf("waited %d rounds, want %d", n, tc.rounds)
			}
			if _, h, _ := heldCounts(c); turn != tc.turn || h != tc.hand {
				t.Fatalf("turn %d with %d bytes held, want turn %d with %d", turn, h, tc.turn, tc.hand)
			}
			if code, _ := c.ws.CloseStatus(); code != tc.code {
				t.Fatalf("close code %d, want %d", code, tc.code)
			}
			c.dropQueue()
		})
	}
}

// A closing socket takes the deltas that fit, as an open one does, and a
// delta over the cap is reported over without closing it; resync then
// leaves a closing socket as it is (TestResyncLeavesClosingSocket).
func TestAClosingSocketTakesDeltasThatFit(t *testing.T) {
	b := newTB(t)
	c := &conn{in: b.in, ws: stalledWS(t), wake: make(chan struct{}, 1), closing: true}
	d := []byte(`{"t":"delta","gen":0,"seq":5,"changes":[]}`)
	if turn := c.enqueueDelta(5, [][]byte{d}); turn != deltaQueued || c.qBytes != int64(len(d)) {
		t.Fatalf("turn %d, %d queued", turn, c.qBytes)
	}
	big := []byte(strings.Repeat("x", int(b.in.privateQueue)))
	if turn := c.enqueueDelta(6, [][]byte{big}); turn != deltaOver || c.qBytes != int64(len(d)) {
		t.Fatalf("turn %d, %d queued", turn, c.qBytes)
	}
	if code, _ := c.ws.CloseStatus(); code != 0 {
		t.Fatalf("closed with %d", code)
	}
}

// recordingServer serves b's sockets, Public or Private, through a listener
// that records the deadlines the board sets on each connection. The listener
// caps the send buffer as b's own servers do, and its gate is never held.
func recordingServer(t *testing.T, b *tb, public bool) (*httptest.Server, *writeGate) {
	t.Helper()
	gate := &writeGate{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Flats-Access")
		r.Header.Del(PublicAccessHeader)
		if public {
			r.Header.Set(PublicAccessHeader, AccessView)
		} else {
			r.Header.Set("X-Flats-Access", "private")
		}
		b.in.ServeHTTP(w, r)
	}))
	srv.Listener = gatedListener{Listener: cappedSendListener{Listener: srv.Listener}, gate: gate}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, gate
}

// A socket whose client stops taking frames is dropped without a close
// frame (1006) once a frame has waited the write timeout, 10 seconds by
// default (6, Limits), Private and Public alike. The test lowers the timeout
// so that it runs fast. It reads the write deadline that the server sets on
// the connection to see that the socket got the lowered timeout, so how long
// the drop takes on the host decides nothing. The client reads the welcome
// and the snapshot of the empty board before it stops, so the short timeout
// only meets frames it never reads. Nothing else closes the socket: the read
// idle limit outlasts the test, the deltas stay under the Private queue cap,
// and a Public socket, whose 1 MiB cap they pass, switches to a snapshot
// (resync) that stalls the same way.
func TestAStalledSocketIsDroppedAfterTheWriteTimeout(t *testing.T) {
	for _, kind := range []string{"private", "public"} {
		t.Run(kind, func(t *testing.T) {
			public := kind == "public"
			b := newTB(t)
			if b.in.writeTimeout != 10*time.Second {
				t.Fatalf("the default write timeout is %v, not 10 seconds", b.in.writeTimeout)
			}
			b.in.writeTimeout = time.Second
			b.in.readIdleTimeout = time.Hour
			srv, gate := recordingServer(t, b, public)
			c := connect(t, srv, map[string]any{"editor": "stall"}, nil)
			c.snapshot()
			// The server wrote the welcome and the snapshot under a deadline
			// one write timeout away. A slow host only shortens the span from
			// the call that set the deadline to the deadline, so a socket
			// still on the default of 10 seconds cannot pass for the 1 second
			// set here.
			d := gate.last.Load().write.Load()
			if d == nil || d.at.IsZero() {
				t.Fatal("the server set no write deadline")
			}
			if span := d.at.Sub(d.when); span > time.Second {
				t.Fatalf("the write deadline is %v away, more than the second set", span)
			}
			var sc *conn
			waitFor(t, "the socket did not register", func() bool {
				for _, o := range b.in.hub.list() {
					if o.public == public {
						sc = o
					}
				}
				return sc != nil
			})
			c.gate.Lock() // the client stops reading
			defer c.gate.Unlock()
			fillBoard(t, b, 600, 4000) // about 2.4 MB of deltas, past the socket buffers
			await(t, "the stalled socket stayed open", sc.ws.Done())
			if code, reason := sc.ws.CloseStatus(); code != 1006 {
				t.Fatalf("closed with %d %q", code, reason)
			}
		})
	}
}

// TestASilentSocketIsClosedAfterTheReadIdleTimeout: the board's read idle
// defaults to the 2 minutes of section 6, every Private and Public socket
// gets the board's setting, and a socket whose client sends nothing is
// closed when it runs out. The test reads the setting from the deadline the
// server sets on the connection, so no check depends on how fast the host
// is.
func TestASilentSocketIsClosedAfterTheReadIdleTimeout(t *testing.T) {
	for _, kind := range []string{"private", "public"} {
		t.Run(kind, func(t *testing.T) {
			b := newTB(t)
			if b.in.readIdleTimeout != wsconn.DefaultReadIdleTimeout {
				t.Fatalf("the board's read idle is %v, not wsconn's default", b.in.readIdleTimeout)
			}
			if wsconn.DefaultReadIdleTimeout != 2*time.Minute {
				t.Fatalf("wsconn's default read idle is %v, not 2 minutes", wsconn.DefaultReadIdleTimeout)
			}
			srv, gate := recordingServer(t, b, kind == "public")

			// Before it reads the hello, the server sets a read deadline the
			// setting away.
			b.in.readIdleTimeout = 5 * time.Minute
			if _, err := dial(t, srv, origin(srv)); err != nil {
				t.Fatal(err)
			}
			var d *recordedDeadline
			waitFor(t, "the server set no read deadline", func() bool {
				if gc := gate.last.Load(); gc != nil {
					d = gc.read.Load()
				}
				return d != nil && d.at.After(d.when)
			})
			if span := d.at.Sub(d.when); span <= 4*time.Minute || span > 5*time.Minute {
				t.Fatalf("the read deadline is %v away, not the 5 minutes set", span)
			}

			// A client that sends nothing, not even a hello, is closed when
			// the limit runs out.
			b.in.readIdleTimeout = 300 * time.Millisecond
			c, err := dial(t, srv, origin(srv))
			if err != nil {
				t.Fatal(err)
			}
			if !c.closed() {
				t.Fatal("a silent socket stayed open")
			}
		})
	}
}

// TestPatienceEndsBeforeTheTestDeadline: a patient wait gives up before the
// test binary's deadline whenever it starts, so a wait that starts late still
// ends with the test's own message, and it never waits more than 30 minutes.
// It keeps back 30 seconds, or a quarter of a timeout under 2 minutes, so a
// short timeout such as an editor's 30 seconds still leaves the wait its
// time.
func TestPatienceEndsBeforeTheTestDeadline(t *testing.T) {
	start := time.Unix(1_760_000_000, 0)
	ci := start.Add(10 * time.Minute) // go test's default timeout
	for _, tc := range []struct {
		name     string
		now      time.Time
		deadline time.Time
		ok       bool
		want     time.Time
	}{
		{"early", start, ci, true, ci.Add(-30 * time.Second)},
		{"late", ci.Add(-40 * time.Second), ci, true, ci.Add(-30 * time.Second)},
		{"past the reserve", ci.Add(-10 * time.Second), ci, true, ci.Add(-10 * time.Second)},
		{"30 s timeout", start.Add(time.Second), start.Add(30 * time.Second), true, start.Add(22500 * time.Millisecond)},
		{"75 s timeout, late", start.Add(43 * time.Second), start.Add(75 * time.Second), true, start.Add(56250 * time.Millisecond)},
		{"far deadline", start, start.Add(2 * time.Hour), true, start.Add(30 * time.Minute)},
		{"no deadline", start, time.Time{}, false, start.Add(30 * time.Minute)},
	} {
		if got := patienceEnd(tc.now, start, tc.deadline, tc.ok); !got.Equal(tc.want) {
			t.Errorf("%s: a wait starting at %v ends at %v, want %v", tc.name, tc.now.Sub(start), got.Sub(start), tc.want.Sub(start))
		}
	}
}

// fillBoard adds n stickies with size characters of text each.
func fillBoard(t *testing.T, b *tb, n, size int) {
	t.Helper()
	for done := 0; done < n; {
		var ops []engine.AgentOp
		for i := done; i < min(n, done+1000); i++ {
			el, _ := json.Marshal(map[string]any{"type": "sticky", "text": noise(size, i), "x": i * 10, "y": 0})
			ops = append(ops, engine.AgentOp{Op: "add", El: el})
		}
		if _, err := b.in.UpdateBoard(context.Background(), UpdateRequest{OpID: "fill-" + randomToken(), Label: "Agent", Ops: ops}, 0); err != nil {
			t.Fatal(err)
		}
		done += len(ops)
	}
}

func heapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// Slow Public viewers of a large board share one copy of its state and
// hold one encoded part each, not the whole encoded board.
func TestSlowPublicViewersShareTheSnapshot(t *testing.T) {
	b := newTB(t)
	fillBoard(t, b, 2000, 4000) // about 8 MB of encoded elements
	// The stalled viewers must still be connected at the reading, however
	// long a slow host takes to get there: the socket's limits outlast the
	// test.
	b.keepStalledSocketsOpen()
	base := heapInUse()
	const viewers = 16
	var clients []*client
	for i := 0; i < viewers; i++ {
		c, err := dial(t, b.pub, origin(b.pub))
		if err != nil {
			t.Fatal(err)
		}
		c.gate.Lock() // the viewer does not read past the welcome
		c.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}})
		clients = append(clients, c)
	}
	defer func() {
		for _, c := range clients {
			c.gate.Unlock()
		}
	}()
	waitFor(t, "not every viewer's socket registered", func() bool {
		n := 0
		for _, c := range b.in.hub.list() {
			if c.public {
				n++
			}
		}
		return n == viewers
	})
	time.Sleep(time.Second) // the pumps fill the sockets and wait
	// A pump still sending or encoding a part holds buffers that are garbage
	// a moment later, so one reading can catch them. What the viewers retain
	// is live in every reading, so one reading within the limit shows they
	// retain no more: read again, every 250 ms and at most 12 times, only
	// while the readings are over it. Check that the viewers were all still
	// connected at that reading.
	grew := int64(heapInUse()) - int64(base)
	for i := 0; i < 12 && grew > 64<<20; i++ {
		t.Logf("reading %d: %d bytes", i, grew)
		time.Sleep(250 * time.Millisecond)
		grew = int64(heapInUse()) - int64(base)
	}
	t.Logf("%d slow viewers retain %d bytes", viewers, grew)
	n := 0
	for _, c := range b.in.hub.list() {
		if c.public {
			n++
		}
	}
	if n != viewers {
		t.Fatalf("%d of %d slow viewers still connected at the reading", n, viewers)
	}
	if grew > 64<<20 {
		t.Fatalf("%d slow Public viewers retain %d bytes", viewers, grew)
	}
	var d *snapData
	b.state(func(*engine.State) { d = b.in.snapCur })
	if d == nil || publicSnaps.Load() != d.cost {
		t.Fatalf("the viewers do not share one charged snapshot state: %v %d", d != nil, publicSnaps.Load())
	}
}

// A Public viewer whose snapshot state would exceed the host's Public
// budget is closed and admitted once the budget has room.
func TestPublicSnapshotStateCountsTowardTheHostBudget(t *testing.T) {
	b := newTB(t)
	// The first viewer must still hold its state when the second is
	// refused, however long a slow host takes to get there: the stalled
	// socket's limits outlast the test.
	b.keepStalledSocketsOpen()
	fillBoard(t, b, 3071, 4000) // a 3 MiB state; its 12 MB transfer stalls
	var cost int64
	b.state(func(st *engine.State) { cost = int64(len(st.Alive())+1) * snapElementCost })
	old := hostPublicCap
	// Room for one state, a stalled socket's bytes in flight (under
	// 1.5 MiB) and deltas, not for a second state.
	hostPublicCap = cost + 3<<20
	defer func() { hostPublicCap = old }()

	a, err := dial(t, b.pub, origin(b.pub))
	if err != nil {
		t.Fatal(err)
	}
	a.gate.Lock() // holds its snapshot state while the transfer stalls
	a.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}})
	waitFor(t, "the stalled viewer's snapshot state was not charged", func() bool { return publicSnaps.Load() == cost })
	fillBoard(t, b, 1, 10) // a new seq needs a new state
	late, err := dial(t, b.pub, origin(b.pub))
	if err != nil {
		t.Fatal(err)
	}
	late.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}})
	if !late.closed() {
		t.Fatal("a viewer beyond the host budget stayed open")
	}
	for _, m := range late.backlog {
		if m["t"] == "snapshot" {
			t.Fatal("a viewer beyond the host budget got a snapshot")
		}
	}
	if publicSnaps.Load() != cost {
		t.Fatalf("charged %d, want the first state's %d", publicSnaps.Load(), cost)
	}
	a.ws.Close(1000, "")
	a.gate.Unlock()
	waitFor(t, "the closed viewer's snapshot state stayed charged", func() bool { return publicSnaps.Load() == 0 })
	c := connect(t, b.pub, nil, nil)
	if _, els, _ := c.snapshot(); len(els) != len(b.alive()) {
		t.Fatalf("snapshot of %d elements", len(els))
	}
}

func imageArchive(t *testing.T, img []byte) []byte {
	t.Helper()
	hash := sha256Hex(img)
	pic := model.Element{ID: eid(), Type: model.TypeImage, Geom: model.Geom{X: 0, Y: 0, W: 8, H: 8}, Z: "5", Asset: hash, Natural: [2]int{8, 8}}
	return buildArchive(t, boardFile{Format: 1, Title: "x", Grid: true}, []model.Element{pic}, map[string][]byte{"assets/" + hash + ".png": img}, nil)
}

func (f *fakeCore) blobBytes() (n int, size int64) {
	f.data.Lock()
	defer f.data.Unlock()
	for _, b := range f.blobs {
		size += int64(len(b))
	}
	return len(f.blobs), size
}

// Imports and agent calls refused for the quota, or as invalid, leave no
// new blob bytes behind.
func TestRefusedImportsAndAgentCallsStoreNoBlobs(t *testing.T) {
	b := newTB(t)
	ctx := context.Background()
	b.core.setQuota(measureUsage(t, b) + 4<<10)
	blobs, size := b.core.blobBytes()
	for i := 0; i < 5; i++ {
		data := imageArchive(t, noisyPNG(t, 64, 64, 100+i)) // about 12 KiB each
		err := b.core.Exclusive(ctx, func(ctx context.Context, other int64) error {
			_, err := b.in.ImportBoard(ctx, ImportRequest{OpID: "refused-import-" + randomToken(), Mode: "add",
				Archive: bytes.NewReader(data), Size: int64(len(data)), Label: "Agent"}, other)
			return err
		})
		var be *Error
		if !errors.As(err, &be) || be.Category != CategoryCapacity {
			t.Fatalf("import %d over quota: %v", i, err)
		}
		if n, s := b.core.blobBytes(); n != blobs || s != size {
			t.Fatalf("refused import %d stored %d blobs (%d bytes)", i, n-blobs, s-size)
		}
	}
	// An invalid agent call with a new image, quota or not.
	for _, quota := range []int64{0, 1 << 30} {
		b.core.setQuota(quota)
		err := b.core.Exclusive(ctx, func(ctx context.Context, other int64) error {
			_, err := b.in.UpdateBoard(ctx, UpdateRequest{OpID: "invalid-" + randomToken(), Label: "Agent",
				Ops: []engine.AgentOp{{Op: "no-such-op"}}, Assets: [][]byte{noisyPNG(t, 16, 16, int(quota%7)+200)}}, other)
			return err
		})
		if err == nil {
			t.Fatal("an invalid agent call was accepted")
		}
		if n, s := b.core.blobBytes(); n != blobs || s != size {
			t.Fatalf("a refused agent call stored %d blobs (%d bytes)", n-blobs, s-size)
		}
	}
	// An admitted one stores its image.
	img := noisyPNG(t, 16, 16, 300)
	err := b.core.Exclusive(ctx, func(ctx context.Context, other int64) error {
		_, err := b.in.UpdateBoard(ctx, UpdateRequest{OpID: "valid-" + randomToken(), Label: "Agent",
			Ops: []engine.AgentOp{{Op: "add", El: json.RawMessage(`{"type":"sticky","text":"ok"}`)}}, Assets: [][]byte{img}}, other)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.core.ReadBlob(ctx, sha256Hex(img)); err != nil {
		t.Fatalf("the admitted image was not stored: %v", err)
	}
}

// Two uploads with room for one: the second is admitted against the first's
// reservation, so only one is stored.
func TestConcurrentUploadsCannotShareHeadroom(t *testing.T) {
	b := newTB(t)
	ctx := context.Background()
	img1, img2 := noisyPNG(t, 64, 64, 1), noisyPNG(t, 64, 64, 2)
	b.core.setQuota(measureUsage(t, b) + int64(len(img1))*3/2)
	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	b.core.data.Lock()
	b.core.putHook = func(hash string) {
		if hash == sha256Hex(img1) {
			once.Do(func() { close(entered); <-proceed })
		}
	}
	b.core.data.Unlock()
	first := make(chan error, 1)
	go func() {
		_, err := b.in.upload(ctx, bytes.NewReader(img1))
		first <- err
	}()
	<-entered // the first upload passed its check and is storing
	_, err := b.in.upload(ctx, bytes.NewReader(img2))
	close(proceed)
	var be *Error
	if !errors.As(err, &be) || be.Category != CategoryCapacity {
		t.Fatalf("the second upload: %v", err)
	}
	if err := <-first; err != nil {
		t.Fatalf("the first upload: %v", err)
	}
	if _, err := b.core.ReadBlob(ctx, sha256Hex(img2)); err == nil {
		t.Fatal("the refused upload was stored")
	}
	b.in.meas.mu.Lock()
	reserved := b.in.meas.reserved
	b.in.meas.mu.Unlock()
	if reserved != 0 {
		t.Fatalf("%d bytes stay reserved", reserved)
	}
}

// A measurement taken under the flat lock already includes what earlier
// imports stored: installing it counts those bytes once, so a write that
// fits next to them is accepted.
func TestFreshMeasurementCountsStoredBytesOnce(t *testing.T) {
	b := newTB(t)
	ctx := context.Background()
	img := noisyPNG(t, 230, 230, 9) // about 200 KiB
	data := imageArchive(t, img)
	err := b.core.Exclusive(ctx, func(ctx context.Context, other int64) error {
		_, err := b.in.ImportBoard(ctx, ImportRequest{OpID: "import-image-1", Mode: "add", Archive: bytes.NewReader(data),
			Size: int64(len(data)), Label: "Agent"}, other)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	b.core.setQuota(measureUsage(t, b) + int64(len(img))/2)
	for i := 0; i < 3; i++ {
		err = b.core.Exclusive(ctx, func(ctx context.Context, other int64) error {
			_, err := b.in.UpdateBoard(ctx, UpdateRequest{OpID: "near-quota-" + randomToken(), Label: "Agent",
				Ops: []engine.AgentOp{{Op: "add", El: json.RawMessage(`{"type":"sticky","text":"fits"}`)}}}, other)
			return err
		})
		if err != nil {
			t.Fatalf("write %d next to the imported image: %v", i, err)
		}
	}

	// An upload stored without the flat lock may or may not be in core's
	// measurement: install measures again itself; a later blob stays
	// counted.
	m := b.in.meas
	m.add(1000, false)
	mark := m.mark()
	b.core.data.Lock()
	measured := b.core.measured
	b.core.data.Unlock()
	m.install(ctx, 123, mark)
	b.core.data.Lock()
	again := b.core.measured
	b.core.data.Unlock()
	fresh, _ := b.core.MeasureOther(ctx)
	if got, _ := m.get(); again != measured+1 || got != fresh {
		t.Fatalf("after an ambiguous install: %d measurements, value %d, want %d", again-measured, got, fresh)
	}
	m.add(7, true)
	if got, _ := m.get(); got != fresh+7 {
		t.Fatalf("a later blob: %d", got)
	}
	m.add(500, true)
	mark = m.mark()
	m.install(ctx, 4000, mark)
	if got, _ := m.get(); got != 4000 {
		t.Fatalf("after a locked install: %d", got)
	}
}

// The reader and the timeout timer decide an assembly's outcome once: the
// host's assembly bytes return to zero, and no batch both times out and
// applies.
func TestAssemblyTimeoutHasOneOutcome(t *testing.T) {
	old := assemblyTimeout
	assemblyTimeout = time.Millisecond
	defer func() { assemblyTimeout = old }()
	b := newTB(t)
	start := hostAssembly.Load()
	c := connect(t, b.priv, map[string]any{"editor": "parts"}, nil)
	c.snapshot()
	n := 1
	answers := 0
	const attempts = 80
	for i := 0; i < attempts; i++ {
		el, _ := json.Marshal(sticky(eid(), "part", float64(i)))
		for k, data := range []string{"[", string(el), "]"} {
			if k > 0 {
				// Around the timeout, so the timer fires between parts.
				time.Sleep(time.Duration(i%5) * 300 * time.Microsecond)
			}
			c.send(map[string]any{"t": "ops_part", "n": n, "part": k + 1, "parts": 3, "data": data})
		}
		m, ok := c.next(func(m map[string]any) bool {
			return (m["t"] == "ack" || m["t"] == "reject" || m["t"] == "fatal") && (m["n"] == nil || int(m["n"].(float64)) == n)
		})
		if !ok || m["t"] == "fatal" {
			t.Fatalf("attempt %d: %v %v", i, ok, m)
		}
		answers++
		if m["t"] == "ack" || m["retry"] == false {
			n++
		}
	}
	extra := 0
	c.quiet(300*time.Millisecond, func(m map[string]any) bool { return false })
	for _, m := range c.backlog {
		if m["t"] == "ack" || m["t"] == "reject" {
			extra++
		}
	}
	if extra > 0 {
		t.Fatalf("%d answers after %d attempts: an assembly had two outcomes", extra, answers)
	}
	c.ws.Close(1000, "")
	waitFor(t, "the host's assembly bytes did not return to where they were", func() bool { return hostAssembly.Load() == start })
}

// A board whose creation stopped after board.db and its schema existed,
// before initialization committed, initializes on the next open with one
// created entry.
func TestInterruptedCreationRecovers(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, path string){
		"empty file": func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"schema only": func(t *testing.T, path string) {
			s, fresh, err := openStore(path)
			if err != nil || !fresh {
				t.Fatalf("openStore: %v %v", fresh, err)
			}
			s.close()
		},
		"uncommitted initialization": func(t *testing.T, path string) {
			// The process stops inside the initialization transaction: a
			// copy of the files then is what the next start finds.
			s, _, err := openStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.close()
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			for _, k := range []string{"store", "seq", noise(9000, 1)} {
				if err := setMeta(context.Background(), tx, k, noise(9000, 2)); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{dbName, dbName + "-wal"} {
				data, err := os.ReadFile(filepath.Join(filepath.Dir(path), name))
				if err != nil {
					continue
				}
				if err := os.WriteFile(path+".crash"+strings.TrimPrefix(name, dbName), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			flat := t.TempDir()
			dir := filepath.Join(flat, "board")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			prepare(t, filepath.Join(dir, dbName))
			for _, suffix := range []string{"", "-wal"} {
				p := filepath.Join(dir, dbName)
				if data, err := os.ReadFile(p + ".crash" + suffix); err == nil {
					os.Remove(p + "-shm")
					if err := os.WriteFile(p+suffix, data, 0o600); err != nil {
						t.Fatal(err)
					}
					os.Remove(p + ".crash" + suffix)
				}
			}
			core := newFakeCore(flat)
			in, created, err := Open(dir, core, Options{Slug: "x", Title: "Recovered"})
			if err != nil || !created {
				t.Fatalf("open: created %v, %v", created, err)
			}
			core.in = in
			defer in.Stop()
			if err := core.importOutbox(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(core.revs) != 1 || core.revs[0].info.Kind != "created" {
				t.Fatalf("revisions %+v", core.revs)
			}
			in.Stop()
			again, created, err := Open(dir, core, Options{Slug: "x"})
			if err != nil || created {
				t.Fatalf("reopen: created %v, %v", created, err)
			}
			again.Stop()
		})
	}
}

// Filtering a revision page by area resolves connectors against the whole
// revision: concatenated pages equal the unpaged result.
func TestRevisionPagesResolveConnectorsAgainstTheWholeRevision(t *testing.T) {
	a := model.Element{ID: "e_a000000001", Type: model.TypeSticky, Geom: model.Geom{X: 10000, Y: 0, W: 100, H: 100}, Z: "1"}
	bb := model.Element{ID: "e_a000000002", Type: model.TypeSticky, Geom: model.Geom{X: 10300, Y: 0, W: 100, H: 100}, Z: "2"}
	cn := model.Element{ID: "e_z000000001", Type: model.TypeConnector, Z: "3",
		Ends: [2]model.End{{El: a.ID, At: [2]float64{1, 0.5}}, {El: bb.ID, At: [2]float64{0, 0.5}}}}
	c := engine.Content{Title: "r", Grid: true, Elements: []model.Element{cn, a, bb}}
	rect := &[4]float64{9900, -100, 600, 300}
	ids := func(p Page) []string {
		var out []string
		for _, e := range p.Elements {
			var m struct{ ID string }
			_ = json.Unmarshal(e, &m)
			out = append(out, m.ID)
		}
		return out
	}
	all, err := ReadContent(c, Query{Rect: rect, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var paged []string
	q := Query{Rect: rect, Limit: 2}
	for {
		p, err := ReadContent(c, q)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, ids(p)...)
		if p.Next == "" {
			break
		}
		q.Cursor = p.Next
	}
	if strings.Join(paged, ",") != strings.Join(ids(all), ",") || len(paged) != 3 {
		t.Fatalf("paged %v, unpaged %v", paged, ids(all))
	}
}

// ContentFromFiles takes an asset's size from the file list and its pixel
// size from what the host learned, reading a blob only the first time.
func TestContentFromFilesReadsKnownAssetsOnce(t *testing.T) {
	board := model.Canonical(boardFile{Format: 1, Title: "t", Grid: true})
	seed := int(time.Now().UnixNano() % 1e9) // the pixel sizes are remembered host-wide
	checked := noisyPNG(t, 7, 5, seed)
	if _, err := CheckImage(checked, 1<<20); err != nil {
		t.Fatal(err)
	}
	unseen := noisyPNG(t, 9, 3, seed+1)
	blobs := map[string][]byte{sha256Hex(board): board, sha256Hex(checked): checked, sha256Hex(unseen): unseen}
	files := []File{{Path: "board.json", Hash: sha256Hex(board), Size: int64(len(board))}}
	for _, img := range [][]byte{checked, unseen} {
		files = append(files, File{Path: "assets/" + sha256Hex(img) + ".png", Hash: sha256Hex(img), Size: int64(len(img))})
	}
	reads := map[string]int{}
	read := func(h string) ([]byte, error) { reads[h]++; return blobs[h], nil }
	for round := 0; round < 2; round++ {
		c, err := ContentFromFiles(files, read)
		if err != nil {
			t.Fatal(err)
		}
		for img, wh := range map[string][2]int{sha256Hex(checked): {7, 5}, sha256Hex(unseen): {9, 3}} {
			a := c.Assets[img]
			if a.W != wh[0] || a.H != wh[1] || a.Mime != "image/png" || a.Bytes != int64(len(blobs[img])) {
				t.Fatalf("round %d asset %+v", round, a)
			}
		}
	}
	if reads[sha256Hex(checked)] != 0 || reads[sha256Hex(unseen)] != 1 {
		t.Fatalf("asset reads %v", reads)
	}
}

// Admission to the host's combined Public budget is atomic across boards:
// two snapshot states (or a state and queued frames) racing for the last
// room never both get it.
func TestPublicHostBudgetAdmissionIsAtomic(t *testing.T) {
	waitFor(t, "earlier tests left the host's Public budget charged", func() bool { return publicQueued.Load() == 0 && publicSnaps.Load() == 0 && publicBudget.Used() == 0 })
	const cost = 4 << 20
	old := hostPublicCap
	hostPublicCap = cost + cost/2 // room for one charge, not two
	defer func() { hostPublicCap = old }()
	for round := 0; round < 2000; round++ {
		d1, d2 := &snapData{cost: cost}, &snapData{cost: cost} // the states of two boards
		var won [2]bool
		var start, wg sync.WaitGroup
		start.Add(1)
		wg.Add(2)
		go func() {
			defer wg.Done()
			start.Wait()
			won[0] = d1.acquirePublic(false)
		}()
		go func() {
			defer wg.Done()
			start.Wait()
			if round%2 == 0 {
				won[1] = d2.acquirePublic(false)
			} else {
				won[1] = reservePublic(&publicQueued, cost) // a Public connection's frames
			}
		}()
		start.Done()
		wg.Wait()
		total := publicQueued.Load() + publicSnaps.Load()
		if won[0] {
			d1.releasePublic(false)
		}
		if won[1] && round%2 == 0 {
			d2.releasePublic(false)
		} else if won[1] {
			publicQueued.Add(-cost)
		}
		if won[0] == won[1] || total > hostPublicCap {
			t.Fatalf("round %d: admitted %v, %d charged against room for one under %d", round, won, total, hostPublicCap)
		}
	}
}

// Snapshot parts count toward the host's Public budget: a viewer whose
// state fits but whose next part does not is closed without a snapshot,
// and nothing stays charged.
func TestPublicSnapshotPartsCountTowardTheHostBudget(t *testing.T) {
	b := newTB(t)
	fillBoard(t, b, 20, 100)
	var cost int64
	b.state(func(st *engine.State) { cost = int64(len(st.Alive())+1) * snapElementCost })
	waitFor(t, "earlier tests left the host's Public budget charged", func() bool { return publicQueued.Load() == 0 && publicSnaps.Load() == 0 && publicBudget.Used() == 0 })
	old := hostPublicCap
	hostPublicCap = cost + maxServerFrame/2 // the state fits, a part does not
	defer func() { hostPublicCap = old }()
	v, err := dial(t, b.pub, origin(b.pub))
	if err != nil {
		t.Fatal(err)
	}
	v.send(map[string]any{"t": "hello", "v": 1, "pending": map[string]any{"count": 0}})
	if !v.closed() {
		t.Fatal("a viewer whose snapshot part exceeds the host budget stayed open")
	}
	for _, m := range v.backlog {
		if m["t"] == "snapshot" {
			t.Fatal("a snapshot part went past the host budget")
		}
	}
	waitFor(t, "the refused viewer left the host's Public budget charged", func() bool { return publicQueued.Load() == 0 && publicSnaps.Load() == 0 && publicBudget.Used() == 0 })
	hostPublicCap = old
	c := connect(t, b.pub, nil, nil)
	if _, els, _ := c.snapshot(); len(els) != len(b.alive()) {
		t.Fatalf("snapshot of %d elements", len(els))
	}
}
