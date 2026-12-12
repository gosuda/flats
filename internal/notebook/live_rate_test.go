package notebook

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/wsconn"
)

// TestLivePublicWatchFloodPreservesNewVisitorAdmission: a Public connection
// gets 4 watches a second with burst 8 (TECH notebook 13), so connections
// that flood watches are closed and a new visitor is admitted. The watch
// limit runs on a clock that moves only when the test moves it, the visitor
// connects once every flood connection is closed, and the waits run for as
// long as the host needs, so how fast the host reads and which waiting
// connection takes a start do not decide the outcome.
func TestLivePublicWatchFloodPreservesNewVisitorAdmission(t *testing.T) {
	f := newWriterFixture(t)
	var clock atomic.Int64
	f.in.live.now = func() time.Time { return time.Unix(0, clock.Load()) }
	end := livePatience(t)
	// One connection pins the watch limit. A watch of the current
	// generation is charged and then ignored, and the reject of a Public
	// action shows that every frame before it was read.
	probe, _ := liveDial(t, f.in, "public", nil)
	liveHelloSend(t, probe, "", f.page.ID)
	livePatientUntil(t, probe, "welcome", end)
	stale := liveWatch{Type: "watch", Generation: 1, Page: f.page.ID, Databases: []ID{}, Pending: []liveScope{}}
	read := func(n string) {
		t.Helper()
		liveSend(t, probe, map[string]any{"type": "action", "n": n})
		if r := livePatientUntil(t, probe, "reject", end); string(r["n"]) != strconv.Quote(n) {
			t.Fatalf("reject %s, want n %s", r["n"], n)
		}
	}
	for range 8 {
		liveSend(t, probe, stale)
	}
	read("1")
	clock.Add(int64(250 * time.Millisecond)) // one more watch at 4 a second
	liveSend(t, probe, stale)
	read("2")
	liveSend(t, probe, stale)
	liveSend(t, probe, map[string]any{"type": "action", "n": "3"})
	if fatal := livePatientUntil(t, probe, "fatal", end); string(fatal["code"]) != `"unavailable"` {
		t.Fatalf("the watch over the limit: %s", mustLiveEnvelope("frame", fatal))
	}

	sent := liveFlood(t, f.page.ID, livePublicPeers(t, f, 32, f.page.ID, "welcome", end))
	// Each flood connection is closed on its ninth watch. The hub drops a
	// connection after its start wait ended, so once it holds none, no
	// flood connection waits for a start.
	for {
		f.in.live.mu.Lock()
		open := len(f.in.live.conns)
		f.in.live.mu.Unlock()
		if open == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d connections still open when the patient wait ran out, which ends before the test deadline and within 30 minutes (%d watch frames)", open, sent.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sent.Load() < 32*8 {
		t.Fatal("flood did not reach every connection's burst allowance")
	}
	visitor, _ := liveDial(t, f.in, "public", nil)
	start := time.Now()
	liveHelloSend(t, visitor, "", f.page.ID)
	if frame := liveAnswer(t, visitor, end); liveType(frame) != "snapshot" {
		t.Fatalf("new visitor refused: %s", mustLiveEnvelope("frame", frame))
	}
	t.Logf("new visitor received a snapshot in %s after %d watch frames", time.Since(start), sent.Load())
}

// TestLivePublicWatchLimitRefillsOnTheWallClock: the hub's clock is
// time.Now unless a test drives it, and this test checks that default: a
// Public connection's watch limit refills as real time passes. After the
// burst of 8, 300 ms is 1.2 watches at 4 a second, so the ninth watch is
// accepted, and a slower host only adds time.
func TestLivePublicWatchLimitRefillsOnTheWallClock(t *testing.T) {
	f := newWriterFixture(t)
	end := livePatience(t)
	peer, _ := liveDial(t, f.in, "public", nil)
	liveHelloSend(t, peer, "", f.page.ID)
	livePatientUntil(t, peer, "welcome", end)
	stale := liveWatch{Type: "watch", Generation: 1, Page: f.page.ID, Databases: []ID{}, Pending: []liveScope{}}
	for range 8 {
		liveSend(t, peer, stale)
	}
	// The reject of a Public action shows that every frame before it was
	// read, so the 300 ms start after the eighth watch was charged.
	liveSend(t, peer, map[string]any{"type": "action", "n": "1"})
	livePatientUntil(t, peer, "reject", end)
	time.Sleep(300 * time.Millisecond)
	liveSend(t, peer, stale)
	liveSend(t, peer, map[string]any{"type": "action", "n": "2"})
	if r := livePatientUntil(t, peer, "reject", end); string(r["n"]) != `"2"` {
		t.Fatalf("reject %s, want n 2", r["n"])
	}
}

// TestLivePublicVisitorDuringWatchFloodGetsRetryableAnswer: while 32
// Public connections that flooded watches stay open, each with a snapshot
// start pending, a new visitor is not refused with a code other than
// unavailable, not closed without an answer, and not let past the start
// limit (TECH notebook 13). The test holds the start limit, so the only
// answer the spec allows is the retryable fatal unavailable after the 10 s
// start wait. That answer must not come sooner than the start wait after
// the visitor's hello, which the server's timer makes certain on any host;
// how much later it comes is not checked. The watch limit's clock moves a
// second at each charge, so that limit never refuses and the flood
// connections stay open. Apart from that clock, nothing the visitor
// asserts depends on the flood connections, because the start limit is
// held. It takes about 13 s: 3 s for the 32 first snapshots at 8 a
// second, then the start wait.
//
// A slow host can lose a flood connection the way the spec allows, and the
// test then skips rather than pass without the overlap: when a flood
// connection gets fatal unavailable, or is closed, once its start wait may
// have run out; when one is closed once the setup ran past the read idle
// limit; and when not all of them are open at the visitor's welcome once
// either limit has passed. A flood connection lost before those limits
// fails the test.
//
// A start wait without its deadline, a timed-out start that answers with
// another code or with nothing, and a start limit that never refuses fail
// TestLivePublicStartTimeoutIsRetryable as well. A watch limit that reads
// time.Now instead of the hub's clock fails this test and not that one.
func TestLivePublicVisitorDuringWatchFloodGetsRetryableAnswer(t *testing.T) {
	f := newWriterFixture(t)
	var clock atomic.Int64
	f.in.live.now = func() time.Time { return time.Unix(0, clock.Add(int64(time.Second))) }
	end := livePatience(t)
	// The flood connections take their first snapshot before the start
	// limit is held, so each start wait begins with its flood.
	setup := time.Now()
	peers := livePublicPeers(t, f, 32, "", "snapshot", end)
	f.in.live.mu.Lock()
	f.in.live.starts = liveRate{last: time.Now().Add(time.Hour)}
	f.in.live.mu.Unlock()
	flood := time.Now()
	// first[i] is when flood connection i was sent its first watch. The
	// server reads that watch later, so the connection's start wait has run
	// for less than time.Since(first[i]).
	first := make([]time.Time, len(peers))
	// lost ends the test when flood connection i is gone before the visitor
	// says hello. The server ends one with fatal unavailable when its start
	// wait runs out, and closes one whose last frame, its hello, is older
	// than the read idle limit. A refused write or a closed read can follow
	// either. fatal says the loss was fatal unavailable, which only the
	// start wait sends.
	lost := func(i int, fatal bool, what string) {
		t.Helper()
		if waited := time.Since(first[i]); waited >= liveStartWait {
			t.Skipf("flood connection %d %s %s after its first watch, at least the %s start wait; the case needs all of them waiting for a start", i, what, waited, liveStartWait)
		}
		if ran := time.Since(setup); !fatal && ran >= wsconn.DefaultReadIdleTimeout {
			t.Skipf("flood connection %d %s %s after the setup began, at least the %s read idle limit; the case needs all of them waiting for a start", i, what, ran, wsconn.DefaultReadIdleTimeout)
		}
		t.Fatalf("flood connection %d %s %s after its first watch and %s after the setup began, before the %s start wait or the %s read idle limit could end it", i, what, time.Since(first[i]), time.Since(setup), liveStartWait, wsconn.DefaultReadIdleTimeout)
	}
	send := func(i int, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := peers[i].WriteFrame(wsconn.OpText, raw); err != nil {
			lost(i, false, "was closed ("+err.Error()+")")
		}
	}
	for i := range peers {
		first[i] = time.Now()
		for generation := 2; generation <= 10; generation++ {
			send(i, liveWatch{Type: "watch", Generation: generation, Page: f.page.ID, Databases: []ID{}, Pending: []liveScope{}})
		}
		send(i, map[string]any{"type": "action", "n": "1"})
	}
	// Each reject shows that the reader took all nine watches, one more
	// than the burst, and kept the connection open.
	for i, peer := range peers {
		if err := peer.NetConn().SetReadDeadline(end); err != nil {
			t.Fatal(err)
		}
		for rejected := false; !rejected; {
			raw, err := peer.ReadMessage(liveServerFrame)
			if err != nil {
				if !time.Now().Before(end) {
					t.Fatalf("flood connection %d: no reject frame before the patient wait ran out, which ends before the test deadline and within 30 minutes: %v", i, err)
				}
				lost(i, false, "was closed before its reject ("+err.Error()+")")
			}
			var frame map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &frame); err != nil {
				t.Fatal(err)
			}
			switch liveType(frame) {
			case "reject":
				if string(frame["n"]) != `"1"` {
					t.Fatalf("flood connection %d: reject %s, want n 1", i, frame["n"])
				}
				rejected = true
			case "fatal":
				if string(frame["code"]) == `"unavailable"` {
					lost(i, true, "got fatal unavailable")
				}
				t.Fatalf("flood connection %d: unexpected frame: %s", i, mustLiveEnvelope("frame", frame))
			}
		}
	}
	// The hub holds each connection until its start wait ended, and before
	// the visitor dials it holds only the flood connections.
	f.in.live.mu.Lock()
	flooding := maps.Clone(f.in.live.conns)
	f.in.live.mu.Unlock()
	visitor, _ := liveDial(t, f.in, "public", nil)
	start := time.Now()
	liveHelloSend(t, visitor, "", f.page.ID)
	livePatientUntil(t, visitor, "welcome", end)
	f.in.live.mu.Lock()
	open := len(f.in.live.conns)
	for c := range flooding {
		if !f.in.live.conns[c] {
			delete(flooding, c)
		}
	}
	f.in.live.mu.Unlock()
	t.Logf("%d connections open at the visitor's welcome, %d of them flood connections, %s after the flood began", open, len(flooding), time.Since(flood))
	if len(flooding) < len(peers) {
		waited, ran := time.Since(first[0]), time.Since(setup)
		if waited >= liveStartWait || ran >= wsconn.DefaultReadIdleTimeout {
			t.Skipf("%d of %d flood connections were open at the visitor's welcome, %s after the first watch and %s after the setup began, at least the %s start wait or the %s read idle limit; the case needs all of them waiting for a start", len(flooding), len(peers), waited, ran, liveStartWait, wsconn.DefaultReadIdleTimeout)
		}
		t.Fatalf("%d of %d flood connections were open at the visitor's welcome, %s after the first watch and %s after the setup began, before the %s start wait or the %s read idle limit could end one", len(flooding), len(peers), waited, ran, liveStartWait, wsconn.DefaultReadIdleTimeout)
	}
	frame := liveAnswer(t, visitor, end)
	waited := time.Since(start)
	if liveType(frame) != "fatal" || string(frame["code"]) != `"unavailable"` {
		t.Fatalf("visitor during a watch flood got %s, want a retryable fatal unavailable", mustLiveEnvelope("frame", frame))
	}
	if waited < liveStartWait {
		t.Fatalf("visitor got fatal unavailable %s after its hello, sooner than the %s start wait", waited, liveStartWait)
	}
	t.Logf("visitor got fatal unavailable in %s", waited)
}

// liveStartWait is how long a Public connection waits for a snapshot start:
// the deadline timer of waitPublicStart in live.go, 10 seconds.
const liveStartWait = 10 * time.Second

// livePublicPeers connects n Public sockets, says hello on each with page and
// reads each up to its first frame of type ready, waiting until end.
func livePublicPeers(t *testing.T, f writerFixture, n int, page ID, ready string, end time.Time) []*wsconn.Conn {
	t.Helper()
	peers := make([]*wsconn.Conn, 0, n)
	for range n {
		peer, _ := liveDial(t, f.in, "public", nil)
		liveHelloSend(t, peer, "", page)
		livePatientUntil(t, peer, ready, end)
		peers = append(peers, peer)
	}
	return peers
}

// liveFlood makes each peer write a watch of page with a rising generation
// every millisecond, and read and drop what the server sends, until the
// test ends. It returns the count of watch frames written.
func liveFlood(t *testing.T, page ID, peers []*wsconn.Conn) *atomic.Int64 {
	ctx, cancel := context.WithCancel(t.Context())
	var workers sync.WaitGroup
	sent := new(atomic.Int64)
	t.Cleanup(func() {
		cancel()
		for _, peer := range peers {
			peer.Abort()
		}
		workers.Wait()
	})
	for _, peer := range peers {
		workers.Go(func() {
			for {
				if _, err := peer.ReadMessage(liveServerFrame); err != nil {
					return
				}
			}
		})
		workers.Go(func() {
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for generation := 2; ; generation++ {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
				raw, _ := json.Marshal(liveWatch{Type: "watch", Generation: generation, Page: page, Databases: []ID{}, Pending: []liveScope{}})
				if peer.WriteFrame(wsconn.OpText, raw) != nil {
					return
				}
				sent.Add(1)
			}
		})
	}
	return sent
}

// liveAnswer reads ws until its first snapshot or fatal frame, waiting until
// end. A wait that runs out says so, since the test deadline or 30 minutes
// then bounds it.
func liveAnswer(t *testing.T, ws *wsconn.Conn, end time.Time) map[string]json.RawMessage {
	t.Helper()
	if err := ws.NetConn().SetReadDeadline(end); err != nil {
		t.Fatal(err)
	}
	for {
		raw, err := ws.ReadMessage(liveServerFrame)
		if err != nil {
			if !time.Now().Before(end) {
				t.Fatalf("no snapshot or fatal frame before the patient wait ran out, which ends before the test deadline and within 30 minutes: %v", err)
			}
			t.Fatalf("the connection ended without a snapshot or fatal frame: %v", err)
		}
		var frame map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &frame); err != nil {
			t.Fatal(err)
		}
		if kind := liveType(frame); kind == "snapshot" || kind == "fatal" {
			return frame
		}
	}
}

// livePatientUntil is liveUntil with one read deadline, end, for the whole
// wait instead of 4 seconds a frame.
func livePatientUntil(t *testing.T, ws *wsconn.Conn, kind string, end time.Time) map[string]json.RawMessage {
	t.Helper()
	if err := ws.NetConn().SetReadDeadline(end); err != nil {
		t.Fatal(err)
	}
	for {
		raw, err := ws.ReadMessage(liveServerFrame)
		if err != nil {
			if !time.Now().Before(end) {
				t.Fatalf("no %s frame before the patient wait ran out, which ends before the test deadline and within 30 minutes: %v", kind, err)
			}
			t.Fatalf("the connection ended before a %s frame: %v", kind, err)
		}
		var frame map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &frame); err != nil {
			t.Fatal(err)
		}
		switch liveType(frame) {
		case kind:
			return frame
		case "fatal", "reject":
			t.Fatalf("unexpected frame: %s", mustLiveEnvelope("frame", frame))
		}
	}
}

// livePatience is when a wait that must not depend on how fast the host is
// gives up: before the test binary's deadline by 30 seconds, or by a quarter
// of the time left when that is shorter, so that the test still reports its
// failure, and at most 30 minutes from now.
func livePatience(t *testing.T) time.Time {
	end := time.Now().Add(30 * time.Minute)
	if d, ok := t.Deadline(); ok {
		if d = d.Add(-min(30*time.Second, time.Until(d)/4)); d.Before(end) {
			end = d
		}
	}
	return end
}

// TestLivePublicStartTimeoutIsRetryable: a Public connection waits ten
// seconds for a snapshot start, a newer watch replaces the waiting generation
// without restarting that wait, and a start that timed out answers fatal
// unavailable and nothing before it (TECH notebook 13). The test holds the
// start limit and the deadline of the start wait. It reads the length the
// wait asked for, sees that seven newer watches begin no second wait, and
// then ends the wait itself, so no step depends on how fast the host is.
func TestLivePublicStartTimeoutIsRetryable(t *testing.T) {
	f := newWriterFixture(t)
	var waits atomic.Int32
	began, timeout := make(chan time.Duration, 1), make(chan time.Time)
	f.in.live.startDeadline = func(d time.Duration) <-chan time.Time {
		if waits.Add(1) == 1 {
			began <- d
		}
		return timeout
	}
	f.in.live.mu.Lock()
	f.in.live.starts = liveRate{last: time.Now().Add(time.Hour)}
	f.in.live.mu.Unlock()
	peer, _ := liveDial(t, f.in, "public", nil)
	liveHelloSend(t, peer, "", f.page.ID)
	liveUntil(t, peer, "welcome")
	if d := await(t, began, "the first snapshot start did not begin its wait"); d != liveStartWait {
		t.Fatalf("the start wait is %s, want %s", d, liveStartWait)
	}
	// The reader hands a watch to the pump before it reads the next frame, so
	// the reject of a Public action shows that the pump took the watch before
	// it.
	for generation := 2; generation <= 8; generation++ {
		liveSend(t, peer, liveWatch{Type: "watch", Generation: generation, Page: f.page.ID, Databases: []ID{}, Pending: []liveScope{}})
		n := strconv.Itoa(generation)
		liveSend(t, peer, map[string]any{"type": "action", "n": n})
		if r := liveReceive(t, peer); liveType(r) != "reject" || string(r["n"]) != strconv.Quote(n) {
			t.Fatalf("after watch %d the visitor got %s while its start waited, want only the reject of action %s", generation, mustLiveEnvelope("frame", r), n)
		}
	}
	// A second wait can begin only after the first ended, and the first has
	// its deadline and the start limit held.
	if n := waits.Load(); n != 1 {
		t.Fatalf("%d start waits began before the first ended, want 1: a newer watch must not restart the wait", n)
	}
	close(timeout)
	if frame := liveReceive(t, peer); liveType(frame) != "fatal" || string(frame["code"]) != `"unavailable"` {
		t.Fatalf("start timeout was not retryable: %s", mustLiveEnvelope("frame", frame))
	}
}

func TestLiveWatchKeepsNewestGenerationWhilePublicStartWaits(t *testing.T) {
	for _, access := range []string{"public", "private"} {
		t.Run(access, func(t *testing.T) {
			f := newWriterFixture(t)
			f.in.live.mu.Lock()
			f.in.live.starts = liveRate{last: time.Now().Add(time.Hour)}
			f.in.live.mu.Unlock()
			peer, _ := liveDial(t, f.in, access, nil)
			session := ""
			if access == "private" {
				session = f.session.Token
			}
			liveHelloSend(t, peer, session, f.page.ID)
			liveUntil(t, peer, "welcome")
			for generation := 2; generation <= 8; generation++ {
				liveSend(t, peer, liveWatch{Type: "watch", Generation: generation, Page: f.page.ID, Databases: []ID{}, Pending: []liveScope{}})
			}
			f.in.live.mu.Lock()
			f.in.live.starts = liveRate{}
			f.in.live.mu.Unlock()
			for {
				frame := liveUntil(t, peer, "snapshot")
				if string(frame["generation"]) == "8" && string(frame["scope"]) == `{"kind":"page","id":"`+string(f.page.ID)+`"}` {
					break
				}
			}
			if access == "private" {
				action := writerAction(f.page, "Still editing")
				raw, err := EncodeAction(action)
				if err != nil {
					t.Fatal(err)
				}
				var frame map[string]any
				if err := json.Unmarshal(raw, &frame); err != nil {
					t.Fatal(err)
				}
				frame["type"] = "action"
				liveSend(t, peer, frame)
				liveUntil(t, peer, "ack")
			}
		})
	}
}
