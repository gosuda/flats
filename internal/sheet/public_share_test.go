package sheet

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/sheet/formula"
	"github.com/gosuda/flats/internal/wsconn"
)

// The tests of the Public share (technical design, sections 12.2 and 13)
// change package state, so none of them runs in parallel. Each measures
// the captures of its tabs with the share out of the way and sets the
// share from those sizes.

// lowerShare sets the Public share to the snapshot cache limit plus
// limit, so that one Public capture may hold limit bytes.
func lowerShare(t *testing.T, limit int64) {
	t.Helper()
	old := publicCaptureBudget.Load()
	t.Cleanup(func() { publicCaptureBudget.Store(old) })
	publicCaptureBudget.Store(snapshotCacheMax + limit)
}

// shareHold is part of the Public share and of the capture budget,
// charged directly, as Public readers that hold it would be.
type shareHold struct{ n int64 }

func holdShare(t *testing.T, n int64) *shareHold {
	t.Helper()
	publicCaptureBytes.Add(n)
	captureBytes.Add(n)
	h := &shareHold{n: n}
	t.Cleanup(h.release)
	return h
}

// holdWholeShare holds what is left of the share.
func holdWholeShare(t *testing.T) *shareHold {
	t.Helper()
	return holdShare(t, publicCaptureBudget.Load()-publicCaptureBytes.Load())
}

// giveBack gives n bytes of the hold back without waking those who wait
// for room.
func (h *shareHold) giveBack(n int64) {
	publicCaptureBytes.Add(-n)
	captureBytes.Add(-n)
	h.n -= n
}

// release gives the rest back and wakes those who wait, as a reader that
// lets go does.
func (h *shareHold) release() {
	h.giveBack(h.n)
	signalCaptureRoom()
}

// holdBudget holds what is left of the capture budget until the test
// ends, so that any capture is refused as unavailable.
func holdBudget(t *testing.T) {
	n := captureBudget - captureBytes.Load()
	captureBytes.Add(n)
	t.Cleanup(func() { captureBytes.Add(-n) })
}

// captureSizes returns the bytes that the capture of a snapshot of a tab
// and that of a CSV download of it reach: a Public capture of more than
// that is refused as too large.
func captureSizes(t *testing.T, e *env, tab TabID) (snapshot, csv int64) {
	t.Helper()
	e.in.mu.RLock()
	defer e.in.mu.RUnlock()
	wb := e.in.wb
	tb := wb.byID[tab]
	c, head, err := wb.captureTab(tb, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newSnapEncoder(c, head); err != nil {
		t.Fatal(err)
	}
	snapshot = c.bytes
	c.release()
	rows, cols := tb.used()
	d, err := wb.captureRange(tb, formula.Range{Last: formula.Pos{Row: rows - 1, Col: cols - 1}}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !d.reserveCSV() {
		t.Fatal("no room for the field buffer")
	}
	csv = d.bytes
	d.release()
	return snapshot, csv
}

// fillText writes n cells of text, each of the character ch size times,
// into column A of a tab from row from on.
func fillText(e *env, tab string, from, n int, ch string, size int) {
	e.t.Helper()
	cell := `["` + strings.Repeat(ch, size) + `"]`
	for row := from; row < from+n; row += 25 {
		list := make([]string, min(25, from+n-row))
		for i := range list {
			list[i] = cell
		}
		e.mustAgent(fmt.Sprintf(`{"ops":[{"op":"write","tab":%q,"at":"A%d","rows":[%s]}]}`, tab, row, strings.Join(list, ",")))
	}
}

// publicKey is the cache key of a tab's Public snapshot under the test
// site's access epoch.
func publicKey(e *env, tab TabID) snapKey {
	h := e.in.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	return snapKey{tab: tab, public: true, epoch: "1", shut: h.epoch}
}

// cachedEntry waits until the snapshot cache holds frames for key.
func cachedEntry(t *testing.T, e *env, key snapKey) *snapEntry {
	t.Helper()
	h := e.in.hub
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		entry := h.snaps[key]
		h.mu.Unlock()
		if entry != nil && entry.refused == nil {
			return entry
		}
		if time.Now().After(deadline) {
			t.Fatalf("the cache holds no snapshot for %+v", key)
		}
	}
}

// until waits for a condition that the host reaches on its own.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen", what)
		}
	}
}

func watchJSON(generation int, tab TabID) string {
	return fmt.Sprintf(`{"type":"watch","generation":%d,"tab":%d}`, generation, tab)
}

// barrier sends two peeks and waits for both answers. The pump takes
// commands in order, so what it decided before is on the wire, and it has
// gone round its loop at least once after the first answer.
func (c *client) barrier(tab TabID) {
	c.t.Helper()
	for id := 1; id <= 2; id++ {
		c.send(fmt.Sprintf(`{"type":"peek","id":%d,"tab":%d,"row":1,"col":1}`, id, tab))
		c.next("peeked")
	}
}

// count returns how many frames of a type the client has taken, with a
// calculating status when calculating is not nil.
func (c *client) count(kind string, calculating any) int {
	n := 0
	for _, f := range c.seen {
		if f["type"] == kind && (calculating == nil || f["calculating"] == calculating) {
			n++
		}
	}
	return n
}

func wantTabRefused(t *testing.T, f map[string]any, generation int, tab TabID, limit int64) {
	t.Helper()
	want := map[string]any{"type": "tab_refused", "generation": float64(generation), "tab": float64(tab),
		"code": "sheet_capacity", "limit": "public_capture", "max": float64(limit)}
	if !reflect.DeepEqual(f, want) {
		t.Fatalf("got %v, want %v", f, want)
	}
}

func tooLargeBody(limit int64) string {
	return fmt.Sprintf(`{"code":"sheet_capacity","limit":"public_capture","max":%d,"retry":false}`+"\n", limit)
}

const helloAnn = `{"type":"hello","version":1,"name":"Ann","pending":0}`

// TestPublicShareRefusesWhileHeld holds the whole Public share. A Public
// download is refused as unavailable and a Public watch waits, while a
// Private download and a Private watch of the same tab go through. When
// the share is free the watch gets its snapshot, and once nothing holds
// them the share and the budget are where they were.
func TestPublicShareRefusesWhileHeld(t *testing.T) {
	e := start(t)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	snap, csv := captureSizes(t, e, tab)
	lowerShare(t, max(snap, csv)+1<<20)
	s := serve(e)
	baseShare, baseBudget := publicCaptureBytes.Load(), captureBytes.Load()
	hold := holdWholeShare(t)

	code, header, body := s.download("public", tab)
	if code != http.StatusServiceUnavailable || header.Get("Retry-After") != "1" || body != `{"code":"unavailable","reason":"capture_budget","retry":true}`+"\n" {
		t.Fatalf("a Public download while the share is held: %d %q %q", code, header.Get("Retry-After"), body)
	}
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	viewer.send(watchJSON(1, tab))
	if st := viewer.next("status"); st["calculating"] != true {
		t.Fatalf("a Public watch while the share is held got %v", st)
	}
	viewer.barrier(tab)
	if n := viewer.count("tab_head", nil); n != 0 {
		t.Fatalf("a Public watch got %d heads while the share is held", n)
	}

	if code, _, body := s.download("private", tab); code != http.StatusOK || !strings.HasPrefix(body, csvBOM+strings.Repeat("x", 100)) {
		t.Fatalf("a Private download while the share is held: %d %q", code, body[:min(len(body), 100)])
	}
	person := s.dial("private", helloAnn)
	person.next("welcome")
	if _, cells := person.watch(1, tab); len(cells) != 20 {
		t.Fatalf("a Private watch while the share is held got %d cells", len(cells))
	}

	hold.release()
	if st := viewer.next("status"); st["calculating"] != false {
		t.Fatalf("after the share was freed the viewer got %v", st)
	}
	if head, cells := viewer.tab(); head["generation"] != 1.0 || len(cells) != 20 {
		t.Fatalf("after the share was freed: generation %v and %d cells", head["generation"], len(cells))
	}
	// An edit drops the kept frames; then nothing holds the share.
	e.mustAgent(`{"ops":[{"op":"write","tab":"Sheet1","at":"B1","rows":[["edit"]]}]}`)
	until(t, "the share and the budget going back", func() bool {
		return publicCaptureBytes.Load() == baseShare && captureBytes.Load() == baseBudget
	})
}

// TestPublicCaptureTooLarge lowers the Public capture limit below a tab's
// captures. A Public download gets 422 and a Public watch tab_refused,
// and the connection stays open. A repeat at the same sequence is refused
// from the cache, with no capture and no start: while the share is held a
// capture would be unavailable. Private routes are not limited. After an edit
// shrinks the tab it opens and downloads.
func TestPublicCaptureTooLarge(t *testing.T) {
	e := start(t)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	snap, csv := captureSizes(t, e, tab)
	limit := min(snap, csv) - 1
	lowerShare(t, limit)
	s := serve(e)

	if code, _, body := s.download("public", tab); code != http.StatusUnprocessableEntity || body != tooLargeBody(limit) {
		t.Fatalf("a Public download of a tab too large: %d %q", code, body)
	}
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	viewer.send(watchJSON(1, tab))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 1, tab, limit)

	hold := holdWholeShare(t)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req, _ := http.NewRequest(method, fmt.Sprintf("%s/public/_sheet/csv?tab=%d", s.server.URL, tab), nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("a repeated Public %s of a tab too large: %d", method, res.StatusCode)
		}
	}
	if _, _, body := s.download("public", tab); body != tooLargeBody(limit) {
		t.Fatalf("a repeated Public download got %q", body)
	}
	before := starts(e)
	viewer.send(watchJSON(2, tab))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 2, tab, limit)
	if after := starts(e); !slices.Equal(after, before) {
		t.Fatalf("the refusal from the cache took a start: %v, then %v", before, after)
	}
	hold.release()

	if code, _, _ := s.download("private", tab); code != http.StatusOK {
		t.Fatalf("a Private download of the tab: %d", code)
	}
	person := s.dial("private", helloAnn)
	person.next("welcome")
	if _, cells := person.watch(1, tab); len(cells) != 20 {
		t.Fatalf("a Private watch got %d cells", len(cells))
	}

	// The connection that was refused still gets the deltas.
	e.mustAgent(`{"ops":[{"op":"clear","tab":"Sheet1","ranges":["A1:A20"]},{"op":"write","tab":"Sheet1","at":"A1","rows":[["small"]]}]}`)
	viewer.next("delta")
	if head, cells := viewer.watch(3, tab); head["generation"] != 3.0 || len(cells) != 1 {
		t.Fatalf("after the tab shrank: generation %v and %d cells", head["generation"], len(cells))
	}
	if code, _, body := s.download("public", tab); code != http.StatusOK || body != csvBOM+"small\r\n" {
		t.Fatalf("a Public download after the tab shrank: %d %q", code, body)
	}
	if n := viewer.count("status", nil); n != 0 {
		t.Fatalf("the viewer was told %d times that the sheet calculates", n)
	}
}

// TestPublicCaptureOfExactlyTheLimitOpens sets the Public capture limit to
// the size of a tab's capture, for a download and then for a watch. Each
// goes through, and with one byte less each is refused: a capture is too
// large only when it passes the limit (section 13).
func TestPublicCaptureOfExactlyTheLimitOpens(t *testing.T) {
	e := start(t)
	e.mustAgent(`{"ops":[{"op":"add_tab","name":"Other"}]}`)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	snap, csv := captureSizes(t, e, tab)
	s := serve(e)

	lowerShare(t, csv)
	if code, _, _ := s.download("public", tab); code != http.StatusOK {
		t.Fatalf("a download of exactly the limit: %d", code)
	}
	lowerShare(t, csv-1)
	if code, _, body := s.download("public", tab); code != http.StatusUnprocessableEntity || body != tooLargeBody(csv-1) {
		t.Fatalf("a download one byte over the limit: %d %q", code, body)
	}

	// The watch is refused first, since the frames of a watch that opened
	// would answer the next one from the cache.
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	lowerShare(t, snap-1)
	viewer.send(watchJSON(1, tab))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 1, tab, snap-1)
	// An edit of another tab drops the refusal from the cache and leaves
	// the capture of this one as it was.
	e.mustAgent(`{"ops":[{"op":"write","tab":"Other","at":"A1","rows":[["x"]]}]}`)
	if again, _ := captureSizes(t, e, tab); again != snap {
		t.Fatalf("the capture went from %d to %d bytes", snap, again)
	}
	lowerShare(t, snap)
	if head, cells := viewer.watch(2, tab); head["tab"] != float64(tab) || len(cells) != 20 {
		t.Fatalf("a watch of exactly the limit: head %v with %d cells", head, len(cells))
	}
}

// TestDownloadAndSnapshotRefusalsAreKeptApart sets the Public capture limit
// between the capture of a tab's download and the larger one of its
// snapshot. The watch is refused and the cache keeps its refusal, and a
// download at the same sequence still goes through: the cache keeps the
// refusal of a download under a key of its own, since a download and a
// snapshot count the same tab differently (sections 12.2 and 13).
func TestDownloadAndSnapshotRefusalsAreKeptApart(t *testing.T) {
	e := start(t)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	snap, csv := captureSizes(t, e, tab)
	if snap <= csv {
		t.Fatalf("the snapshot's capture of %d bytes is not larger than the download's of %d", snap, csv)
	}
	limit := csv + (snap-csv)/2
	lowerShare(t, limit)
	s := serve(e)
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	viewer.send(watchJSON(1, tab))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 1, tab, limit)
	if code, _, body := s.download("public", tab); code != http.StatusOK || !strings.HasPrefix(body, csvBOM+"x") {
		t.Fatalf("a download after the watch was refused: %d %q", code, body[:min(len(body), 100)])
	}
}

// countRetries replaces the timer of a pending watch's retry by one that
// never fires, and counts how often a connection arms it.
func countRetries(t *testing.T) *atomic.Int64 {
	var arms atomic.Int64
	old := pendingRetryAfter
	pendingRetryAfter = func(time.Duration) <-chan time.Time {
		arms.Add(1)
		return nil
	}
	t.Cleanup(func() { pendingRetryAfter = old })
	return &arms
}

// TestPendingWatchThenRefused is a watch that waits for the share and is
// then refused: either its own capture finds the tab grown past the
// limit, or another connection's refusal is in the cache when the watch
// is tried again, while the full budget would refuse a capture. Either
// way the client is told once that the wait is over and gets one
// tab_refused, and the connection arms no retry after it.
func TestPendingWatchThenRefused(t *testing.T) {
	for _, memo := range []bool{false, true} {
		name := "capture"
		if memo {
			name = "memo"
		}
		t.Run(name, func(t *testing.T) { pendingThenRefused(t, memo) })
	}
}

func pendingThenRefused(t *testing.T, memo bool) {
	arms := countRetries(t)
	e := start(t)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	snap, _ := captureSizes(t, e, tab)
	// The memo variant refuses inside the cells, where a refused capture
	// wakes nobody, so the pending watch stays put until the share frees.
	limit := snap + 64<<10
	if memo {
		limit = 64 << 10
	}
	lowerShare(t, limit)
	s := serve(e)
	hold := holdWholeShare(t)
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	viewer.send(watchJSON(1, tab))
	if st := viewer.next("status"); st["calculating"] != true {
		t.Fatalf("the watch got %v while the share is held", st)
	}
	if memo {
		// The share is free again, but no waiting watch is told.
		hold.giveBack(hold.n)
		other := s.dial("public", helloV1)
		other.next("welcome")
		other.send(watchJSON(1, tab))
		wantTabRefused(t, other.next("tab_refused", "tab_head", "status"), 1, tab, limit)
		holdBudget(t)
	} else {
		// The tab grows past the limit while its watch waits.
		fillText(e, "Sheet1", 21, 20, "x", formula.MaxTextLen)
	}
	hold.release()
	if st := viewer.next("status", "tab_refused", "tab_head"); st["type"] != "status" || st["calculating"] != false {
		t.Fatalf("after the share was freed the viewer got %v", st)
	}
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 1, tab, limit)
	armed := arms.Load()
	viewer.barrier(tab)
	if n := arms.Load() - armed; n != 0 {
		t.Fatalf("the connection armed %d retries after the refusal", n)
	}
	if on, off, refused, heads := viewer.count("status", true), viewer.count("status", false), viewer.count("tab_refused", nil), viewer.count("tab_head", nil); on != 1 || off != 1 || refused != 1 || heads != 0 {
		t.Fatalf("the viewer got %d calculating:true, %d calculating:false, %d tab_refused and %d heads: %v", on, off, refused, heads, viewer.kinds())
	}
}

// TestRefusedWatchKeepsTheWatchedTab refuses a watch of a second tab. The
// connection goes on with the tab it watched, and a later resync goes
// above the generation of the refused watch.
func TestRefusedWatchKeepsTheWatchedTab(t *testing.T) {
	e := start(t)
	e.mustAgent(`{"ops":[{"op":"add_tab","name":"Big"},{"op":"write","tab":"Sheet1","at":"A1","rows":[["before"]]}]}`)
	fillText(e, "Big", 1, 20, "x", formula.MaxTextLen)
	small, big := e.tabID("Sheet1"), e.tabID("Big")
	snap, _ := captureSizes(t, e, big)
	limit := snap - 1
	lowerShare(t, limit)
	s := serve(e)
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	if head, _ := viewer.watch(1, small); head["tab"] != float64(small) {
		t.Fatalf("head %v", head)
	}
	viewer.send(watchJSON(2, big))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head"), 2, big, limit)

	e.mustAgent(`{"ops":[{"op":"write","tab":"Sheet1","at":"A1","rows":[["after"]]}]}`)
	_, row, col := e.ids("A1")
	want := fmt.Sprint([]any{[]any{float64(row), []any{[]any{float64(col), "t", "after"}}}})
	if d := viewer.next("delta"); fmt.Sprint(d["cells"]) != want {
		t.Fatalf("the watched tab's delta carries %v, want %s", d["cells"], want)
	}

	// A new format list resyncs every connection that watches a tab.
	h := e.in.hub
	h.mu.Lock()
	h.restyle()
	h.mu.Unlock()
	h.wake()
	r := viewer.next("resync")
	if g, _ := r["generation"].(float64); g <= 2 {
		t.Fatalf("the resync after a refused generation 2 has generation %v", r["generation"])
	}
	if head, cells := viewer.tab(); head["tab"] != float64(small) || head["generation"] != r["generation"] || len(cells) != 1 {
		t.Fatalf("after the resync: head %v with %d cells", head, len(cells))
	}
}

// TestRefusedWatchOfAGoneTabNamesTheFirstTab watches a tab that is gone
// when the host takes the watch. The host captures the first tab in its
// place, and when that one is too large the tab_refused names the first
// tab, the one that was captured, not the one asked for (section 12.2).
func TestRefusedWatchOfAGoneTabNamesTheFirstTab(t *testing.T) {
	e := start(t)
	e.mustAgent(`{"ops":[{"op":"add_tab","name":"Gone"}]}`)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	first, gone := e.tabID("Sheet1"), e.tabID("Gone")
	e.mustAgent(`{"ops":[{"op":"delete_tab","tab":"Gone"}]}`)
	snap, _ := captureSizes(t, e, first)
	limit := snap - 1
	lowerShare(t, limit)
	viewer := serve(e).dial("public", helloV1)
	viewer.next("welcome")
	viewer.send(watchJSON(1, gone))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 1, first, limit)
}

// TestPublicKeptFramesCountInTheShare checks that the frames a Public
// snapshot keeps in the cache are in the share while the cache holds them.
func TestPublicKeptFramesCountInTheShare(t *testing.T) {
	e := start(t)
	e.mustAgent(`{"ops":[{"op":"write","tab":"Sheet1","at":"A1","rows":[["kept"]]}]}`)
	tab := e.tabID("Sheet1")
	s := serve(e)
	base := publicCaptureBytes.Load()
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	viewer.watch(1, tab)
	entry := cachedEntry(t, e, publicKey(e, tab))
	h := e.in.hub
	h.mu.Lock()
	bytes := entry.bytes
	h.mu.Unlock()
	if bytes == 0 {
		t.Fatal("the cached entry holds no bytes")
	}
	// The capture the entry was encoded from goes back after the entry is
	// cached.
	until(t, "the share holding the kept frames", func() bool { return publicCaptureBytes.Load()-base == bytes })
	e.mustAgent(`{"ops":[{"op":"write","tab":"Sheet1","at":"A1","rows":[["edit"]]}]}`)
	until(t, "the share going back", func() bool { return publicCaptureBytes.Load() == base })
}

// TestEmptyMemoDropWakesNobody drops a cache that holds only a refusal.
// It held no bytes, so no watch that waits for room is woken.
func TestEmptyMemoDropWakesNobody(t *testing.T) {
	h := newHub()
	key := snapKey{tab: 1, public: true, csv: true}
	h.refuse(key, 0, 0, capacity("public_capture", publicCaptureLimit(), 0))
	h.mu.Lock()
	kept := h.snaps[key]
	h.mu.Unlock()
	if kept == nil || kept.refused == nil || kept.bytes != 0 {
		t.Fatalf("the cache keeps %+v", kept)
	}
	freed, done := awaitCaptureRoom()
	defer done()
	h.mu.Lock()
	h.dropSnaps()
	h.mu.Unlock()
	select {
	case <-freed:
		t.Fatal("dropping a refusal woke the watches that wait for room")
	default:
	}
}

// TestPublicCaptureLimitLeavesRoomForTheCache keeps the frames of one tab
// in the cache, which holds part of the share. A tab just within the
// Public capture limit still opens without an edit, and one just over it
// is refused at once, whatever the share holds.
func TestPublicCaptureLimitLeavesRoomForTheCache(t *testing.T) {
	e := start(t)
	e.mustAgent(`{"ops":[{"op":"add_tab","name":"B"},{"op":"add_tab","name":"C"},{"op":"write","tab":"Sheet1","at":"A1","rows":[["cached"]]}]}`)
	fillText(e, "Sheet1", 2, 10, "x", formula.MaxTextLen)
	fillText(e, "B", 1, 20, "x", formula.MaxTextLen)
	fillText(e, "C", 1, 20, "x", formula.MaxTextLen)
	a, b, c := e.tabID("Sheet1"), e.tabID("B"), e.tabID("C")
	s := serve(e)
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	viewer.watch(1, a)
	cachedEntry(t, e, publicKey(e, a))

	snapB, _ := captureSizes(t, e, b)
	lowerShare(t, snapB+1<<10)
	if head, cells := viewer.watch(2, b); head["tab"] != float64(b) || len(cells) != 20 {
		t.Fatalf("a tab within the limit: head %v with %d cells", head, len(cells))
	}
	snapC, _ := captureSizes(t, e, c)
	limit := snapC - 1<<10
	lowerShare(t, limit)
	viewer.send(watchJSON(3, c))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 3, c, limit)
}

// TestPublicCaptureLimitComesBeforeTheShare leaves the share room for the
// Public capture limit and no more, as when the snapshot cache holds all it
// may, and asks for a tab over the limit. The charge that passes the limit
// also passes the share, and the capture is refused for its size, with 422
// and tab_refused, not as unavailable: the limit is checked first
// (section 13).
func TestPublicCaptureLimitComesBeforeTheShare(t *testing.T) {
	e := start(t)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	snap, csv := captureSizes(t, e, tab)
	limit := min(snap, csv) - 1
	lowerShare(t, limit)
	s := serve(e)
	holdShare(t, publicCaptureBudget.Load()-publicCaptureBytes.Load()-limit)
	if code, _, body := s.download("public", tab); code != http.StatusUnprocessableEntity || body != tooLargeBody(limit) {
		t.Fatalf("a download over the limit: %d %q", code, body)
	}
	viewer := s.dial("public", helloV1)
	viewer.next("welcome")
	viewer.send(watchJSON(1, tab))
	wantTabRefused(t, viewer.next("tab_refused", "tab_head", "status"), 1, tab, limit)
}

// stalledViewer opens a Public connection with a small receive buffer,
// reads its welcome, watches a tab and reads nothing more.
func (s *site) stalledViewer(t *testing.T, tab TabID) *wsconn.Conn {
	t.Helper()
	host := strings.TrimPrefix(s.server.URL, "http://")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := wsconn.Dial(ctx, func(ctx context.Context) (net.Conn, error) { return cappedDial(ctx, "tcp", host) }, host, "/public/_sheet/ws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ws.Abort)
	if err := ws.Send(helloV1); err != nil {
		t.Fatal(err)
	}
	for {
		raw, err := ws.ReadMessage(1 << 20)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, `"type":"welcome"`) {
			break
		}
	}
	if err := ws.Send(watchJSON(1, tab)); err != nil {
		t.Fatal(err)
	}
	return ws
}

// TestDroppedEntryStaysInTheShareWhileSent keeps a cached entry of more
// than 16 MiB that a Public client which reads nothing still sends. An
// edit drops it from the cache, but its bytes stay in the share until that
// client is gone.
func TestDroppedEntryStaysInTheShareWhileSent(t *testing.T) {
	e := start(t)
	// 160 cells of 32,767 four-byte characters: about 21 MB of frames,
	// about ten times what the capped socket buffers (cappedDial,
	// cappedSendListener) and the 1 MiB Public send queue can hold.
	fillText(e, "Sheet1", 1, 160, "\U0001F600", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	s := serve(e)
	base := publicCaptureBytes.Load()
	reader := s.dial("public", helloV1)
	reader.next("welcome")
	reader.watch(1, tab)
	entry := cachedEntry(t, e, publicKey(e, tab))
	h := e.in.hub
	h.mu.Lock()
	bytes := entry.bytes
	h.mu.Unlock()
	if bytes < 16<<20 {
		t.Fatalf("the entry holds %d bytes", bytes)
	}
	until(t, "the share holding the kept frames", func() bool { return publicCaptureBytes.Load()-base == bytes })

	stalled := s.stalledViewer(t, tab)
	refs := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return entry.refs
	}
	until(t, "the stalled client sending the entry", func() bool { return refs() >= 2 })
	cached := snapshotCached.Load()
	if refs() < 2 {
		t.Fatal("the stalled client finished sending the entry")
	}
	e.mustAgent(`{"ops":[{"op":"write","tab":"Sheet1","at":"B1","rows":[["edit"]]}]}`)
	if refs() < 1 {
		t.Fatal("the stalled client finished sending the entry")
	}
	if dropped := cached - snapshotCached.Load(); dropped != bytes {
		t.Fatalf("the cache dropped %d bytes of an entry of %d", dropped, bytes)
	}
	if held := publicCaptureBytes.Load() - base; held != bytes {
		t.Fatalf("the share holds %d bytes while an entry of %d is still sent", held, bytes)
	}
	stalled.Abort()
	until(t, "the share going back", func() bool { return publicCaptureBytes.Load() == base })
}

// TestKeepWithoutRoomChangesNothing fills, in turn, the share, the cache
// and the budget so that each has less room than one frame. keep then
// keeps nothing and leaves every count as it was.
func TestKeepWithoutRoomChangesNothing(t *testing.T) {
	rest := make([]byte, 1000)
	n := int64(len(rest)) + entryFrameCost
	counts := func() [3]int64 {
		return [3]int64{captureBytes.Load(), snapshotCached.Load(), publicCaptureBytes.Load()}
	}
	for _, fill := range []struct {
		name string
		set  func() (undo func())
	}{
		{"share", func() func() {
			old := publicCaptureBudget.Load()
			publicCaptureBudget.Store(publicCaptureBytes.Load() + n - 1)
			return func() { publicCaptureBudget.Store(old) }
		}},
		{"cache", func() func() {
			add := snapshotCacheMax - snapshotCached.Load() - n + 1
			snapshotCached.Add(add)
			return func() { snapshotCached.Add(-add) }
		}},
		{"budget", func() func() {
			add := captureBudget - captureBytes.Load() - n + 1
			captureBytes.Add(add)
			return func() { captureBytes.Add(-add) }
		}},
	} {
		t.Run(fill.name, func(t *testing.T) {
			undo := fill.set()
			defer undo()
			entry := &snapEntry{public: true}
			before := counts()
			if _, ok := entry.keep("rows", rest); ok {
				t.Fatal("keep kept a frame without room")
			}
			if after := counts(); after != before || entry.bytes != 0 || len(entry.frames) != 0 {
				t.Fatalf("counts %v became %v; the entry holds %d bytes", before, after, entry.bytes)
			}
		})
	}
	// With room, keep charges all three, and giving the entry up returns
	// them.
	entry := &snapEntry{public: true}
	before := counts()
	if _, ok := entry.keep("rows", rest); !ok {
		t.Fatal("keep found no room")
	}
	if after := counts(); after != [3]int64{before[0] + n, before[1] + n, before[2] + n} {
		t.Fatalf("keep moved the counts %v to %v", before, after)
	}
	entry.giveUp()
	if after := counts(); after != before {
		t.Fatalf("giveUp left the counts %v at %v", before, after)
	}
}

// TestReserveWithoutBudgetChangesNothing fills the capture budget and asks
// for more for a Public capture. reserve refuses it as unavailable, not as
// too large, and gives back the part of the share it took before it found
// the budget full: the share, the budget and the capture are as they were
// (section 13).
func TestReserveWithoutBudgetChangesNothing(t *testing.T) {
	holdBudget(t)
	c := &capture{public: true}
	share, budget := publicCaptureBytes.Load(), captureBytes.Load()
	if c.reserve(1 << 10) {
		t.Fatal("reserve charged a capture with the budget full")
	}
	if s, b := publicCaptureBytes.Load(), captureBytes.Load(); s != share || b != budget || c.bytes != 0 {
		t.Fatalf("the share went from %d to %d and the budget from %d to %d; the capture holds %d bytes", share, s, budget, b, c.bytes)
	}
	if err := c.refusal(); c.tooLarge || err.Reason != "capture_budget" {
		t.Fatalf("the refusal is %+v, too large %v", err, c.tooLarge)
	}
}
