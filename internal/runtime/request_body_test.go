package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gosuda/flats/internal/ostest"
)

// Tests that change bodyGrace are not parallel.

func TestWorkerBodyBudgetRefusesOnlyBodies(t *testing.T) {
	t.Parallel()
	w := &worker{}
	w.bodies.used = maxBufferedBodies - 5
	rw := httptest.NewRecorder()
	w.ServeHTTP(rw, httptest.NewRequest(http.MethodPost, "http://flat.test/", strings.NewReader("0123456789")))
	if rw.Code != http.StatusServiceUnavailable || rw.Header().Get("Retry-After") == "" || rw.Header().Get("Connection") != "close" {
		t.Fatalf("over budget: %d %v", rw.Code, rw.Header())
	}
	// A chunked body is counted as it arrives.
	r := httptest.NewRequest(http.MethodPost, "http://flat.test/", io.MultiReader(strings.NewReader("abc"), strings.NewReader("defgh")))
	r.ContentLength = -1
	if _, release, err := w.readBody(httptest.NewRecorder(), r); err != errBodiesBusy {
		t.Fatalf("chunked over budget: %v", err)
	} else {
		release()
	}
	if w.bodies.used != maxBufferedBodies-5 {
		t.Fatalf("budget leaked: %d", maxBufferedBodies-w.bodies.used)
	}
	// Requests without a body never need the budget.
	body, release, err := w.readBody(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://flat.test/", nil))
	release()
	if err != nil || len(body) != 0 {
		t.Fatalf("GET: %q %v", body, err)
	}
	w.bodies.used = 0
	r = httptest.NewRequest(http.MethodPost, "http://flat.test/", strings.NewReader("abcde"))
	r.ContentLength = -1
	body, release, err = w.readBody(httptest.NewRecorder(), r)
	if err != nil || string(body) != "abcde" || w.bodies.used != int64(cap(body)) {
		t.Fatalf("chunked: %q %v used %d", body, err, w.bodies.used)
	}
	release()
	if w.bodies.used != 0 {
		t.Fatalf("not released: %d", w.bodies.used)
	}
}

// A body is read into memory that the budget already counts: a declared
// length exactly, a chunked body as its buffer grows, never past the limit.
func TestWorkerBodyBufferIsBudgeted(t *testing.T) {
	t.Parallel()
	w := &worker{}
	r := httptest.NewRequest(http.MethodPost, "http://flat.test/", strings.NewReader("x"))
	body, release, err := w.readBody(httptest.NewRecorder(), r)
	if err != nil || string(body) != "x" || cap(body) != 1 || w.bodies.used != 1 {
		t.Fatalf("declared: %q cap %d used %d %v", body, cap(body), w.bodies.used, err)
	}
	release()
	data := bytes.Repeat([]byte("0123456789abcdef"), 6000)
	r = httptest.NewRequest(http.MethodPost, "http://flat.test/", iotest.OneByteReader(bytes.NewReader(data)))
	r.ContentLength = -1
	body, release, err = w.readBody(httptest.NewRecorder(), r)
	if err != nil || !bytes.Equal(body, data) || w.bodies.used != int64(cap(body)) || cap(body) > 2*len(data) {
		t.Fatalf("chunked: %d bytes cap %d used %d %v", len(body), cap(body), w.bodies.used, err)
	}
	release()
	r = httptest.NewRequest(http.MethodPost, "http://flat.test/", io.LimitReader(zeros{}, MaxRequestBody+1))
	r.ContentLength = -1
	var mbe *http.MaxBytesError
	if _, release, err = w.readBody(httptest.NewRecorder(), r); !errors.As(err, &mbe) {
		t.Fatalf("oversize chunked: %v", err)
	}
	if w.bodies.used > MaxRequestBody {
		t.Fatalf("oversize chunked held %d", w.bodies.used)
	}
	release()
	if w.bodies.used != 0 {
		t.Fatalf("not released: %d", w.bodies.used)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestWorkerRejectsDeclaredOversizeBodyUnread(t *testing.T) {
	t.Parallel()
	w := &worker{}
	r := httptest.NewRequest(http.MethodPost, "http://flat.test/", nil)
	r.Body = io.NopCloser(readFunc(func([]byte) (int, error) { t.Fatal("body read"); return 0, nil }))
	r.ContentLength = MaxRequestBody + 1
	rw := httptest.NewRecorder()
	w.ServeHTTP(rw, r)
	if rw.Code != http.StatusRequestEntityTooLarge || w.bodies.used != 0 {
		t.Fatalf("status %d, used %d", rw.Code, w.bodies.used)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// bodyServer serves readBody over a real connection and reports each result.
func bodyServer(t *testing.T) (*worker, string) {
	t.Helper()
	w := &worker{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, release, err := w.readBody(rw, r)
		defer release()
		if err != nil {
			rw.Header().Set("Connection", "close")
			http.Error(rw, err.Error(), http.StatusRequestTimeout)
			return
		}
		fmt.Fprintf(rw, "%d", len(body))
	}))
	t.Cleanup(srv.Close)
	return w, strings.TrimPrefix(srv.URL, "http://")
}

// stalledUpload declares a body of 100 bytes to addr, sends 7 of them and
// returns the status of the answer. The rest never comes, so only the body's
// deadline can answer, however late; the test gives up at its patience.
func stalledUpload(t *testing.T, addr string) int {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start, end := time.Now(), patience(t)
	conn.SetDeadline(end)
	fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: flat.test\r\nContent-Length: 100\r\n\r\nstalled")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("stalled body: %v after %s", err, waited(start, end))
	}
	resp.Body.Close()
	return resp.StatusCode
}

// deadlineWriter stands for a visitor's connection and records the read
// deadlines set on it: http.ResponseController passes them to
// SetReadDeadline.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	mu  sync.Mutex
	set []time.Time
}

func (d *deadlineWriter) SetReadDeadline(at time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.set = append(d.set, at)
	return nil
}

// last returns the read deadline in force: the one set last, or none.
func (d *deadlineWriter) last() (at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.set) > 0 {
		at = d.set[len(d.set)-1]
	}
	return at
}

// uploadRate is the documented minimum upload rate in bytes a second
// (docs/runtime-api-v1.md, "16 KiB/s"), not read from the product.
const uploadRate = 16 << 10

// steadyBody is a request body of size bytes that arrives in parts of at
// most uploadRate bytes; the last part ends it, as net/http ends a body of
// a declared length. For each part it records how many bytes came before it
// and the read deadline that was then in force on rw. No real time passes
// between its parts: the deadlines say how long each might have taken.
type steadyBody struct {
	rw   *deadlineWriter
	size int64

	mu    sync.Mutex // the proxy reads the body in a goroutine of its transport
	sent  int64
	first time.Time // when the first part was asked for
	had   []int64
	by    []time.Time
}

func (b *steadyBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sent == b.size {
		return 0, io.EOF
	}
	if b.sent == 0 {
		b.first = time.Now()
	}
	b.had, b.by = append(b.had, b.sent), append(b.by, b.rw.last())
	n := min(int64(len(p)), uploadRate, b.size-b.sent)
	for i := range p[:n] {
		p[i] = 'u'
	}
	if b.sent += n; b.sent == b.size {
		return int(n), io.EOF
	}
	return int(n), nil
}

// check fails the test unless each part of b had the read deadline of the
// minimum upload rate, and the connection has none after the body. The
// deadline of the first part is bodyGrace after the start of the body, which
// the product read from the clock between before and the first part. Each
// later deadline is a second later for every uploadRate bytes that came
// before its part, to the nanosecond. So an upload at the minimum rate may
// take longer than the grace period, and no deadline is left that could end
// the request's context while the handler runs.
func (b *steadyBody) check(t *testing.T, before time.Time) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sent != b.size || len(b.by) < 2 {
		t.Fatalf("%d of %d bytes were read in %d parts, want all of them in several", b.sent, b.size, len(b.by))
	}
	later := make([]time.Duration, len(b.by))
	for i, by := range b.by {
		if by.IsZero() {
			t.Fatalf("the part after %d bytes had no read deadline", b.had[i])
		}
		later[i] = by.Sub(b.by[0])
	}
	t.Logf("read deadlines of the parts: the first %v after the request was made, the others %v after the first", b.by[0].Sub(before).Round(time.Microsecond), later[1:])
	for i, got := range later {
		if want := time.Duration(b.had[i]) * time.Second / uploadRate; got != want {
			t.Fatalf("the part after %d bytes had until %v after the first part's deadline, want %v", b.had[i], got, want)
		}
	}
	if start := b.by[0].Add(-bodyGrace); start.Before(before) || start.After(b.first) {
		t.Fatalf("the first part had until %v after the request was made, want bodyGrace (%v) after a start within %v of it", b.by[0].Sub(before), bodyGrace, b.first.Sub(before))
	}
	if left := b.rw.last(); !left.IsZero() {
		t.Fatalf("a read deadline was left on the connection after the body, %v after the first part's", left.Sub(b.by[0]))
	}
}

func TestRequestBodyMinimumRate(t *testing.T) {
	// A visitor gets the 408 through the proxy: TestProxiedRequestBodyMinimumRate.
	ostest.SkipOnWindows(t, "on the worker's own socket a reset discards the 408 before the proxy reads it")
	old := bodyGrace
	bodyGrace = 300 * time.Millisecond
	defer func() { bodyGrace = old }()
	w, addr := bodyServer(t)

	// A stalled body times out after the grace period.
	if code := stalledUpload(t, addr); code != http.StatusRequestTimeout {
		t.Fatalf("stalled body: %d", code)
	}
	// An upload that keeps arriving at the minimum rate may take longer than
	// the grace period: every 16 KiB gives the rest of the body a second more.
	rw := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	up := &steadyBody{rw: rw, size: 5 * uploadRate}
	r := httptest.NewRequest(http.MethodPost, "http://flat.test/", up)
	r.ContentLength = up.size
	before := time.Now()
	body, release, err := w.readBody(rw, r)
	release()
	if err != nil || len(body) != 5*uploadRate {
		t.Fatalf("steady upload: %d bytes, %v", len(body), err)
	}
	up.check(t, before)
	deadline := time.Now().Add(5 * time.Second)
	for w.bodies.used != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if w.bodies.used != 0 {
		t.Fatalf("budget not released: %d", w.bodies.used)
	}
}

// After the body is read, its deadline must not end the request's context
// while the handler still runs: readBody leaves no read deadline on the
// connection. The connection is a recorded one, so that the test does not
// depend on how soon a real one delivers the body.
func TestRequestBodyDeadlineCleared(t *testing.T) {
	t.Parallel()
	rw := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodPost, "http://flat.test/", strings.NewReader("0123456789"))
	body, release, err := (&worker{}).readBody(rw, r)
	release()
	if err != nil || string(body) != "0123456789" {
		t.Fatalf("body %q, %v", body, err)
	}
	if len(rw.set) < 2 || rw.set[0].IsZero() || !rw.last().IsZero() {
		t.Fatalf("read deadlines %v, want one for the body and none left after it", rw.set)
	}
}

// budgetEngine records the worker's body budget while its handler runs.
type budgetEngine struct {
	w    *worker
	used int64
	out  string
}

func (e *budgetEngine) handle(context.Context, []byte) ([]byte, error) {
	e.used = e.w.bodies.used
	return []byte(e.out), nil
}
func (*budgetEngine) close() {}

// budgetWriter records the worker's body budget when the response starts.
type budgetWriter struct {
	*httptest.ResponseRecorder
	w    *worker
	used int64
}

func (b *budgetWriter) WriteHeader(code int) {
	b.used = b.w.bodies.used
	b.ResponseRecorder.WriteHeader(code)
}

// A visitor who stops reading the response must not hold the flat's body
// budget: the body is released once the handler returns.
func TestWorkerReleasesBodyBeforeResponse(t *testing.T) {
	t.Parallel()
	for _, out := range []string{`{"status":200,"body":"ok"}`, `{"status":700}`} {
		w := &worker{log: newChildLog(io.Discard), spec: workerSpec{TimeoutMS: 1000}}
		eng := &budgetEngine{w: w, out: out}
		w.eng = eng
		rw := &budgetWriter{ResponseRecorder: httptest.NewRecorder(), w: w, used: -1}
		w.ServeHTTP(rw, httptest.NewRequest(http.MethodPost, "http://flat.test/", strings.NewReader("0123456789")))
		if eng.used != 10 || rw.used != 0 || w.bodies.used != 0 {
			t.Fatalf("%s: budget while handling %d, at response %d, after %d", out, eng.used, rw.used, w.bodies.used)
		}
	}
}

// Upgrade headers on a flat without WebSocket handlers do not bypass the
// body budget: the request is handled, and counted, as ordinary HTTP.
func TestWorkerUnhandledUpgradeUsesBodyBudget(t *testing.T) {
	t.Parallel()
	w := &worker{}
	w.bodies.used = maxBufferedBodies - 5
	r := httptest.NewRequest(http.MethodGet, "http://flat.test/", strings.NewReader("0123456789"))
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	rw := httptest.NewRecorder()
	w.ServeHTTP(rw, r)
	if rw.Code != http.StatusServiceUnavailable || w.bodies.used != maxBufferedBodies-5 {
		t.Fatalf("status %d, used %d", rw.Code, maxBufferedBodies-w.bodies.used)
	}
}

// Through the manager's proxy, a stalled visitor gets 408 from the visitor
// side even though the worker (another process) keeps its own 30 s grace,
// a steady upload passes, and no deadline is left to end a slow handler.
// The steady upload comes over a recorded connection, where the deadlines
// that the proxy sets for the visitor can be read.
func TestProxiedRequestBodyMinimumRate(t *testing.T) {
	old := bodyGrace
	bodyGrace = 300 * time.Millisecond
	defer func() { bodyGrace = old }()
	m := newManager(t)
	f := mustStart(t, m, "slow-body", map[string]string{"index.js": `export default { async fetch(req) { return new Response(String((await req.text()).length)); } };`}, "index.js", nil)
	if code := stalledUpload(t, strings.TrimPrefix(f.srv.URL, "http://")); code != http.StatusRequestTimeout {
		t.Fatalf("stalled body: %d", code)
	}
	rw := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	up := &steadyBody{rw: rw, size: 5 * uploadRate}
	r := httptest.NewRequest(http.MethodPost, "http://flat.test/", up)
	r.ContentLength = up.size
	before := time.Now()
	f.inst.ServeHTTP(rw, r)
	if rw.Code != http.StatusOK || rw.Body.String() != fmt.Sprint(5*uploadRate) {
		t.Fatalf("steady upload: %d %q", rw.Code, rw.Body)
	}
	up.check(t, before)
}

// When the worker refuses a body it has not read, the visitor gets the
// refusal and a closed connection at once, not after its upload deadline.
// The test puts that deadline, bodyGrace, an hour away, beyond its own
// deadline: an answer it reads has not waited for it. The worker keeps the
// stalled uploads as long (testBodyBudgetEnv).
func TestProxiedEarlyBodyRefusalIsImmediate(t *testing.T) {
	old := bodyGrace
	t.Cleanup(func() { bodyGrace = old }) // after the Manager and the flat have stopped
	bodyGrace = time.Hour
	m := newManager(t)
	m.Env = append(m.Env, testBodyBudgetEnv+"=1")
	f := mustStart(t, m, "busy-body", map[string]string{"index.js": `export default { async fetch(req) { return new Response(String((await req.text()).length)); } };`}, "index.js", nil)
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	open := func(length int, sent string) net.Conn {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: flat.test\r\nContent-Length: %d\r\n\r\n%s", length, sent)
		return conn
	}
	// Stalled uploads that declare the full limit reserve the whole budget.
	for i := 0; i < maxBufferedBodies/MaxRequestBody; i++ {
		open(MaxRequestBody, "")
	}
	// The worker is another process: it logs its budget at each reservation.
	full := fmt.Sprintf("test-body-budget: %d", maxBufferedBodies)
	if !waitPatiently(t, func() bool { return f.logs.find(full) }) {
		t.Fatalf("the stalled uploads did not reserve the worker's whole body budget; logs:\n%s", f.logs)
	}
	conn := open(1000, "x")
	start, end := time.Now(), patience(t)
	conn.SetDeadline(end)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("refusal: %v %v after %s", resp, err, waited(start, end))
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if _, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("503 then %v after %s", err, waited(start, end))
	}
	t.Logf("refused and closed after %v", time.Since(start).Round(time.Millisecond))
}

func TestRequestJSONMatchesMarshal(t *testing.T) {
	p := reqPayload{Method: "POST", URL: "http://flat.test/", Headers: map[string]string{"x-a": "b"}}
	bodies := [][]byte{
		{},
		[]byte("hi"),
		[]byte("\"\\<>&\b\f\n\r\t\x00\x01\x1f\x7f"),
		[]byte("héllo — 한국어 🌍"),
		[]byte("  "),
		{0xff, 0xfe, 0x80},
		[]byte("valid � replacement"),
		{0xed, 0xa0, 0x80},
		bytes.Repeat([]byte("0123456789abcdef"), 6000),
	}
	for _, body := range bodies {
		s := string(body)
		p.Body = &s
		want, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("marshal %q: %v", body[:min(8, len(body))], err)
		}
		if got := requestJSON(p, body); !bytes.Equal(got, want) {
			t.Fatalf("body %q: got %q want %q", body[:min(8, len(body))], got[:min(80, len(got))], want[:min(80, len(want))])
		}
	}
	p.Body = nil
	want, _ := json.Marshal(p)
	if got := requestJSON(p, nil); !bytes.Equal(got, want) {
		t.Fatalf("nil body: got %q want %q", got, want)
	}
}
