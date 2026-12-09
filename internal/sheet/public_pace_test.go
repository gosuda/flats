package sheet

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/sheet/formula"
)

// deadlineRecorder is a response writer that takes write deadlines, as a
// connection does, and records the deadline each write was given.
type deadlineRecorder struct {
	header   http.Header
	deadline time.Time
	writes   []time.Time
}

func (r *deadlineRecorder) Header() http.Header { return r.header }

func (r *deadlineRecorder) WriteHeader(int) {}

func (r *deadlineRecorder) Write(p []byte) (int, error) {
	r.writes = append(r.writes, r.deadline)
	return len(p), nil
}

func (r *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	r.deadline = t
	return nil
}

// TestPublicCSVPaceDeadlines checks the deadline of each write of a paced
// download (section 13) with a stepped clock: the earlier of 15 seconds
// after the write and 30 seconds after the first write plus the bytes
// written so far at 64 KiB a second, also when that is already past. A
// download without a pace always has 15 seconds. The paced writer uses the
// pace that every Public download gets, so a change of its grace or rate
// fails here.
func TestPublicCSVPaceDeadlines(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	now := t0
	write := func(w *cancelWriter, at time.Duration, n int) {
		t.Helper()
		now = t0.Add(at)
		if _, err := w.Write(make([]byte, n)); err != nil {
			t.Fatal(err)
		}
	}
	rec := &deadlineRecorder{header: http.Header{}}
	paced := &cancelWriter{ctx: context.Background(), w: rec, pace: publicCSVPace.Load(),
		now: func() time.Time { return now }}
	write(paced, 0, len(csvBOM))
	write(paced, 20*time.Second, 64<<10)
	write(paced, 60*time.Second, 64<<10)
	want := []time.Time{
		// The byte order mark starts the clock; 15 seconds come first.
		t0.Add(15 * time.Second),
		// 30 s plus 65,539 bytes at 65,536 a second, before the 35 s of
		// the write wait.
		t0.Add(31*time.Second + 45_776*time.Nanosecond),
		// 30 s plus 131,075 bytes at 65,536 a second, already past.
		t0.Add(32*time.Second + 45_776*time.Nanosecond),
	}
	if fmt.Sprint(rec.writes) != fmt.Sprint(want) {
		t.Fatalf("paced deadlines %v, want %v", rec.writes, want)
	}

	rec = &deadlineRecorder{header: http.Header{}}
	plain := &cancelWriter{ctx: context.Background(), w: rec, now: func() time.Time { return now }}
	write(plain, 0, len(csvBOM))
	write(plain, 60*time.Second, 64<<10)
	if want := []time.Time{t0.Add(15 * time.Second), t0.Add(75 * time.Second)}; fmt.Sprint(rec.writes) != fmt.Sprint(want) {
		t.Fatalf("deadlines without a pace %v, want %v", rec.writes, want)
	}
}

// TestPrivateDownloadKeepsNoPace downloads a tab through the instance on
// either route, with a pace of 1 GiB a second after a millisecond. Each
// write of the Public download has a deadline of the pace, before the
// write wait, and each write of the Private download has the whole write
// wait: only a Public download keeps the pace (section 13).
func TestPrivateDownloadKeepsNoPace(t *testing.T) {
	old := publicCSVPace.Load()
	publicCSVPace.Store(&csvPace{grace: time.Millisecond, rate: 1 << 30})
	t.Cleanup(func() { publicCSVPace.Store(old) })
	e := start(t)
	fillText(e, "Sheet1", 1, 20, "x", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	for _, private := range []bool{true, false} {
		rec := &deadlineRecorder{header: http.Header{}}
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/_sheet/csv?tab=%d", tab), nil)
		if private {
			req.Header.Set("X-Flats-Access", "private")
		}
		began := time.Now()
		e.in.ServeHTTP(rec, req)
		if len(rec.writes) == 0 {
			t.Fatalf("the download (private %v) wrote nothing", private)
		}
		// A write without a deadline, as of an error, has the zero time.
		wait := began.Add(responseWriteWait)
		for i, d := range rec.writes {
			if d.Before(began) || d.Before(wait) == private {
				t.Fatalf("write %d of the download (private %v) had a deadline %v after the request", i, private, d.Sub(began))
			}
		}
	}
}

// TestStalledPublicDownloadEnds requests a Public download over a
// connection that then reads nothing, with the write wait at 60 seconds
// and a pace of 1 MiB a second after 100 ms. The pace ends the response,
// and the capture leaves the budget and the share, well before the write
// wait would. The client caps its receive buffer before it connects, so
// that the download stalls whatever the host's buffer sizes, and then
// reads what the server wrote, which is less than the file. The 30 s bound
// is only there to end a broken run.
func TestStalledPublicDownloadEnds(t *testing.T) {
	oldWait, oldPace := responseWriteWait, publicCSVPace.Load()
	responseWriteWait = 60 * time.Second
	publicCSVPace.Store(&csvPace{grace: 100 * time.Millisecond, rate: 1 << 20})
	t.Cleanup(func() {
		responseWriteWait = oldWait
		publicCSVPace.Store(oldPace)
	})
	e := start(t)
	// 100 cells of 32,767 four-byte characters: about 13.1 MB of CSV, far
	// more than the capped buffers of the connection take.
	fillText(e, "Sheet1", 1, 100, "\U0001F600", formula.MaxTextLen)
	tab := e.tabID("Sheet1")
	s := serve(e)
	host := strings.TrimPrefix(s.server.URL, "http://")
	baseBudget, baseShare := captureBytes.Load(), publicCaptureBytes.Load()
	conn, err := cappedDial(context.Background(), "tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET /public/_sheet/csv?tab=%d HTTP/1.1\r\nHost: %s\r\n\r\n", tab, host); err != nil {
		t.Fatal(err)
	}
	held := false
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		charged, shared, inUse := captureBytes.Load()-baseBudget, publicCaptureBytes.Load()-baseShare, e.in.inflight.Load()
		held = held || shared > 0
		if held && charged == 0 && shared == 0 && inUse == 0 {
			break
		}
		if time.Now().After(deadline) {
			if !held {
				t.Fatal("the download never held the share")
			}
			t.Fatalf("30 s after the request %d bytes are charged, %d of them in the share, and %d requests are in flight", charged, shared, inUse)
		}
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, _ := io.Copy(io.Discard, conn); n >= 100*formula.MaxTextLen*4 {
		t.Fatalf("the client read %d bytes, the whole file, so the download never stalled", n)
	}
}
