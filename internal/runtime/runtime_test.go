package runtime

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/ostest"
	"github.com/gosuda/flats/internal/wsconn"
	"github.com/tetratelabs/wazero"
)

const testWorkerEnv = "FLATS_TEST_WORKER"

// Test worker switches: testUnassignedLogEnv makes the worker log a line
// before it receives its spec; testSlowWarmUpEnv makes a pre-started worker
// log "test-warm-up: <dir>" in its database warm-up and then stay in it
// until a file <dir>.release exists (at most testSlowWarmUp); a pre-started
// worker given a flat named
// testDieAdoptedFlat exits when its spec arrives, before it acknowledges
// it; any worker given testDieAckedFlat exits right after acknowledging it;
// testBodyBudgetEnv makes the worker log "test-body-budget: N" when a
// request body has reserved memory, N being the bytes the worker then
// holds, and keep a stalled body for an hour instead of the 30 s bodyGrace;
// testHandlerLimitEnv makes the worker log "test-handler-limit: METHOD PATH
// LEFT" when it has set the deadline of a request's handler, LEFT being the
// time then left to that deadline, or "none".
const (
	testUnassignedLogEnv = "FLATS_TEST_UNASSIGNED_LOG"
	testSlowWarmUpEnv    = "FLATS_TEST_SLOW_WARMUP"
	testBodyBudgetEnv    = "FLATS_TEST_BODY_BUDGET"
	testHandlerLimitEnv  = "FLATS_TEST_HANDLER_LIMIT"
	testSlowWarmUp       = 30 * time.Second
	testDieAdoptedFlat   = "die-when-adopted"
	testDieAckedFlat     = "die-after-spec-ack"
)

// testImageEnv forwards the suite's image mode switches (image.go) to the
// workers of test Managers; the production environment stays minimal.
func testImageEnv() []string {
	var env []string
	for _, k := range []string{"FLATS_NO_IMAGES", "FLATS_FORCE_IMAGES"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Tests call t.Parallel unless their result depends on elapsed time or on
// state of the whole process: t.Setenv, package variables and hooks that a
// test replaces, wall-clock latency or activation budgets, rate limits that
// refill over time, and requests that take a large share of the request
// timeout. Go runs those serial tests first and starts the parallel tests
// after them, so no other test of this package competes with them. A
// parallel test may bound a server-side timeout only with seconds of slack.
//
// TestMain doubles as the worker binary: Manager re-executes this test
// binary with FLATS_TEST_WORKER=1 (the only variable in its environment).
func TestMain(m *testing.M) {
	if os.Getenv(testWorkerEnv) == "1" {
		if os.Getenv(testUnassignedLogEnv) == "1" {
			stderrLog.send(childMsg{T: "log", Level: "info", Msg: "test-worker-unassigned"})
		}
		if os.Getenv(testSlowWarmUpEnv) == "1" {
			warmDatabaseHook = func(dir string) {
				stderrLog.send(childMsg{T: "log", Level: "info", Msg: "test-warm-up: " + dir})
				for end := time.Now().Add(testSlowWarmUp); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
					if _, err := os.Stat(dir + ".release"); err == nil {
						break
					}
				}
			}
		}
		if os.Getenv(testBodyBudgetEnv) == "1" {
			bodyGrace = time.Hour
			bodyTakenHook = func(used int64) {
				stderrLog.send(childMsg{T: "log", Level: "info", Msg: fmt.Sprintf("test-body-budget: %d", used)})
			}
		}
		if os.Getenv(testHandlerLimitEnv) == "1" {
			handlerLimitHook = func(ctx context.Context, r *http.Request) {
				left := "none"
				if at, ok := ctx.Deadline(); ok {
					left = time.Until(at).String()
				}
				stderrLog.send(childMsg{T: "log", Level: "info", Msg: fmt.Sprintf("test-handler-limit: %s %s %s", r.Method, r.URL.Path, left)})
			}
		}
		keys := []string{}
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			keys = append(keys, k)
		}
		sort.Strings(keys)
		// Variable NAMES only, so the sandbox test can check the environment.
		// Logged once the worker has its flat, so that a pre-started worker
		// reports them to its instance rather than to the Manager log.
		afterSpec(func(spec []byte, prewarmed bool) {
			var ws workerSpec
			if prewarmed && json.Unmarshal(spec, &ws) == nil && ws.Flat == testDieAdoptedFlat {
				os.Exit(3)
			}
			stderrLog.send(childMsg{T: "log", Level: "info", Msg: "test-env-keys: " + strings.Join(keys, ",")})
		})
		specAcknowledged = func(ws workerSpec) {
			if ws.Flat == testDieAckedFlat {
				os.Exit(3)
			}
		}
		if err := WorkerMain(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "worker:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// wazero caches its version string on first use without a lock. Create
	// one runtime before parallel tests create theirs in this process.
	ctx := context.Background()
	wazero.NewRuntime(ctx).Close(ctx)
	code := m.Run()
	if cacheRoot != "" {
		os.RemoveAll(cacheRoot)
	}
	os.Exit(code)
}

var (
	cacheOnce  sync.Once
	cacheRoot  string
	cacheErr   error
	managerSeq atomic.Int64
)

func newManager(t *testing.T) *Manager {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A disposable, process-private root shares the compilation cache across
	// tests without touching another test run or operator state.
	cacheOnce.Do(func() {
		cacheRoot, cacheErr = os.MkdirTemp(ostest.TempRoot(), "flats-runtime-test-")
		if cacheErr == nil {
			cacheErr = os.Mkdir(filepath.Join(cacheRoot, "cache"), 0o700)
		}
	})
	if cacheErr != nil {
		t.Fatal(cacheErr)
	}
	// Each Manager gets its own DataDir because starting one removes the
	// sockets in DataDir/run, which would break workers of parallel tests.
	// DataDir/cache links to the shared compilation cache.
	dir := filepath.Join(cacheRoot, fmt.Sprintf("m%d", managerSeq.Add(1)))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ostest.LinkDir(t, filepath.Join(cacheRoot, "cache"), filepath.Join(dir, "cache")); err != nil {
		t.Fatal(err)
	}
	m := &Manager{DataDir: dir, Exe: exe, Env: append([]string{testWorkerEnv + "=1"}, testImageEnv()...), Logf: t.Logf, Timeout: 60 * time.Second}
	t.Cleanup(m.Close)
	return m
}

// afterSpec runs fn in a test worker just before WorkerMain reads the spec
// line from stdin, which follows the prewarm line of a pre-started worker.
func afterSpec(fn func(spec []byte, prewarmed bool)) {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	in := os.Stdin
	os.Stdin = r
	go func() {
		defer w.Close()
		br := bufio.NewReader(in)
		prewarmed, done := false, false
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				if !done && strings.HasPrefix(string(line), `{"prewarm":`) {
					prewarmed = true
				} else if !done {
					done = true
					fn(line, prewarmed)
				}
				if _, werr := w.Write(line); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
}

type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) add(level, msg string) {
	l.mu.Lock()
	l.lines = append(l.lines, level+": "+msg)
	l.mu.Unlock()
}

func (l *logs) find(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// after returns what follows sub in the first line that holds it.
func (l *logs) after(sub string) (rest string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if _, rest, ok = strings.Cut(s, sub); ok {
			return rest, true
		}
	}
	return "", false
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func (l *logs) waitFor(t *testing.T, sub string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !l.find(sub) {
		if time.Now().After(deadline) {
			t.Fatalf("log %q not seen; logs:\n%s", sub, l)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// patience is when a wait that must not depend on how fast the host is
// gives up: before the test binary's deadline by 30 seconds, or by a quarter
// of the time left when that is shorter, so that the test still reports its
// failure, and at most 30 minutes from now.
func patience(t *testing.T) time.Time {
	end := time.Now().Add(30 * time.Minute)
	if d, ok := t.Deadline(); ok {
		if d = d.Add(-min(30*time.Second, time.Until(d)/4)); d.Before(end) {
			end = d
		}
	}
	return end
}

// waited words, for a failure message, the time since start of a wait that
// had until end, the test's patience. When the wait ran until then it says
// so: the test gave up, and no timeout of the product ended the wait.
func waited(start, end time.Time) string {
	took := time.Since(start).Round(time.Millisecond).String()
	if time.Now().Before(end) {
		return took
	}
	return took + ", when the test's patience ran out"
}

// waitPatiently waits for cond until patience and reports whether it held.
func waitPatiently(t *testing.T, cond func() bool) bool {
	t.Helper()
	for start, end := time.Now(), patience(t); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Logf("gave up after %s", waited(start, end))
			return false
		}
	}
	return true
}

type flat struct {
	inst    core.Instance
	srv     *httptest.Server
	client  *http.Client
	dial    func(context.Context) (net.Conn, error)
	logs    *logs
	dataDir string
	root    string
	spec    core.RuntimeSpec
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type flatOption func(*core.RuntimeSpec)

func withUsageSink(sink core.UsageSink) flatOption {
	return func(s *core.RuntimeSpec) { s.Usage = sink }
}

func startFlat(t *testing.T, m *Manager, name string, files map[string]string, entry string, env map[string]string, opts ...flatOption) (*flat, error) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "versions", "1")
	os.MkdirAll(dir, 0o755)
	writeFiles(t, dir, files)
	f := &flat{logs: &logs{}, dataDir: filepath.Join(root, "data"), root: root}
	f.spec = core.RuntimeSpec{Flat: name, Version: 1, Dir: dir, Entry: entry, DataDir: f.dataDir, Env: env, Log: f.logs.add}
	for _, opt := range opts {
		opt(&f.spec)
	}
	inst, err := m.Start(context.Background(), f.spec)
	if err != nil {
		return nil, err
	}
	f.inst = inst
	f.srv = httptest.NewServer(inst)
	t.Cleanup(func() {
		f.srv.Close()
		f.inst.Stop()
		if f.logs.find("DATA RACE") || f.logs.find("panic:") {
			t.Errorf("worker reported a race or panic:\n%s", f.logs)
		}
	})
	return f, nil
}

func mustStart(t *testing.T, m *Manager, name string, files map[string]string, entry string, env map[string]string, opts ...flatOption) *flat {
	t.Helper()
	f, err := startFlat(t, m, name, files, entry, env, opts...)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return f
}

type result struct {
	status int
	header http.Header
	body   string
}

func (f *flat) do(t *testing.T, method, path, body string, hdr ...string) result {
	t.Helper()
	return f.doContext(t, context.Background(), method, path, body, hdr...)
}

// doContext is do for a request that a broken flat may never answer: the
// request ends with ctx, whose deadline is the test's patience, and the
// test fails then.
func (f *flat) doContext(t *testing.T, ctx context.Context, method, path, body string, hdr ...string) result {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequestWithContext(ctx, method, f.srv.URL+path, rd)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	client := cmp.Or(f.client, http.DefaultClient)
	start := time.Now()
	resp, err := client.Do(req)
	if end, ok := ctx.Deadline(); err != nil && ok {
		err = fmt.Errorf("%w after %s", err, waited(start, end))
	}
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return result{resp.StatusCode, resp.Header, string(b)}
}

func (f *flat) get(t *testing.T, path string) result { return f.do(t, "GET", path, "") }

// wantHandlerLimit checks the deadline that the worker of f set for the
// handler of request, a method and a path: it is no later than timeout after
// the worker set it. The worker logged the time that was left to the deadline
// then (testHandlerLimitEnv), and a late host only makes that reading
// smaller. A test passes the documented timeout and not the product's
// constant, so that a changed default fails. This does not show that the
// handler is stopped at its deadline.
func (f *flat) wantHandlerLimit(t *testing.T, request string, timeout time.Duration) {
	t.Helper()
	var logged string
	if !waitPatiently(t, func() (ok bool) {
		logged, ok = f.logs.after("test-handler-limit: " + request + " ")
		return ok
	}) {
		t.Fatalf("the worker logged no handler deadline for %s; logs:\n%s", request, f.logs)
	}
	left, err := time.ParseDuration(logged)
	if err != nil {
		t.Fatalf("the handler of %s has no deadline: %q", request, logged)
	}
	t.Logf("the handler of %s had %v to its deadline when the worker set it", request, left)
	if left > timeout {
		t.Fatalf("the worker would stop the handler of %s only %v after its start, want at the %v timeout", request, left, timeout)
	}
}

func (f *flat) json(t *testing.T, path string, v any) {
	t.Helper()
	r := f.get(t, path)
	if r.status != 200 {
		t.Fatalf("GET %s = %d %q; logs:\n%s", path, r.status, r.body, f.logs)
	}
	if err := json.Unmarshal([]byte(r.body), v); err != nil {
		t.Fatalf("GET %s: %v in %q", path, err, r.body)
	}
}

func TestFetchResponse(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "hello", map[string]string{
		"index.js": `
import { greet } from "./lib/greet.js";
export default {
  async fetch(request, env) {
    const u = new URL(request.url);
    if (u.pathname === "/plain") return { status: 202, headers: { "x-kind": "plain" }, body: "plain body" };
    if (u.pathname === "/json") return Response.json({ q: u.searchParams.get("q"), n: 1 }, { status: 201 });
    if (u.pathname === "/echo") return Response.json({ method: request.method, url: request.url,
        ct: request.headers["content-type"], viaGet: request.headers.get("X-Test"), body: request.body, text: await request.text() });
    if (u.pathname === "/bin") return new Response(new Uint8Array([0, 1, 2, 255]), { headers: { "content-type": "application/octet-stream" } });
    if (u.pathname === "/bigbin") {
      const b = new Uint8Array((2 << 20) + 5);
      for (let i = 0; i < 256; i++) b[i] = (i * 7) & 255;
      for (let n = 256; n < b.length; n *= 2) b.copyWithin(n, 0, n);
      return new Response(b.subarray(3, b.length - 2), { headers: { "content-type": "application/octet-stream" } });
    }
    if (u.pathname === "/sharedbin") {
      const b = new Uint8Array(new SharedArrayBuffer(8));
      b.set([9, 8, 7, 6, 5, 4, 3, 2]);
      return new Response(b.subarray(1, 6), { headers: { "content-type": "application/octet-stream" } });
    }
    if (u.pathname === "/redirect") return Response.redirect("/plain", 307);
    if (u.pathname === "/throw") throw new Error("boom secret detail");
    const h = new Headers({ "Content-Type": "text/html; charset=utf-8" });
    h.append("Set-Cookie", "a=1"); h.append("Set-Cookie", "b=2");
    return new Response(greet("<b>flats</b>"), { status: 200, headers: h });
  }
}`,
		"lib/greet.js": `export const greet = (s) => "hello " + s;`,
	}, "index.js", nil)

	r := f.get(t, "/")
	if r.status != 200 || r.body != "hello <b>flats</b>" || r.header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("GET / = %d %q %v", r.status, r.body, r.header)
	}
	if c := r.header.Values("Set-Cookie"); !slices.Equal(c, []string{"a=1", "b=2"}) {
		t.Fatalf("Set-Cookie = %v", c)
	}
	r = f.get(t, "/plain")
	if r.status != 202 || r.body != "plain body" || r.header.Get("X-Kind") != "plain" {
		t.Fatalf("plain = %d %q %v", r.status, r.body, r.header)
	}
	r = f.get(t, "/json?q=a%20b")
	if r.status != 201 || r.body != `{"q":"a b","n":1}` || r.header.Get("Content-Type") != "application/json" {
		t.Fatalf("json = %d %q %v", r.status, r.body, r.header)
	}
	r = f.do(t, "POST", "/echo?x=1", `{"hi":true}`, "Content-Type", "application/json", "X-Test", "yes")
	var echo map[string]any
	json.Unmarshal([]byte(r.body), &echo)
	if echo["method"] != "POST" || echo["body"] != `{"hi":true}` || echo["text"] != `{"hi":true}` || echo["ct"] != "application/json" || echo["viaGet"] != "yes" ||
		!strings.HasSuffix(fmt.Sprint(echo["url"]), "/echo?x=1") || !strings.HasPrefix(fmt.Sprint(echo["url"]), "http://127.0.0.1:") {
		t.Fatalf("echo = %d %q", r.status, r.body)
	}
	r = f.get(t, "/bin")
	if r.body != "\x00\x01\x02\xff" {
		t.Fatalf("bin = %q", r.body)
	}
	r = f.get(t, "/bigbin")
	// 2 MiB is not a multiple of 3, so the encoding ends in padding.
	if r.status != 200 || len(r.body) != 2<<20 {
		t.Fatalf("bigbin = %d, %d bytes", r.status, len(r.body))
	}
	for i := range len(r.body) {
		if r.body[i] != byte((i+3)*7) {
			t.Fatalf("bigbin byte %d = %d", i, r.body[i])
		}
	}
	r = f.get(t, "/sharedbin")
	if r.status != 200 || r.body != "\x08\x07\x06\x05\x04" {
		t.Fatalf("sharedbin = %d %q", r.status, r.body)
	}
	req, _ := http.NewRequest("GET", f.srv.URL+"/redirect", nil)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil || resp.StatusCode != 307 || resp.Header.Get("Location") != "/plain" {
		t.Fatalf("redirect = %v %v", resp, err)
	}
	resp.Body.Close()
	r = f.get(t, "/throw")
	if r.status != 500 || strings.Contains(r.body, "boom") {
		t.Fatalf("throw = %d %q (no details may reach the visitor)", r.status, r.body)
	}
	f.logs.waitFor(t, "boom secret detail")
	// Request body cap.
	r = f.do(t, "POST", "/echo", strings.Repeat("x", MaxRequestBody+1))
	if r.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("big body = %d", r.status)
	}
	if r := f.get(t, "/plain"); r.status != 202 {
		t.Fatalf("after big body = %d", r.status)
	}
}

const dbApp = `
export default {
  async fetch(request, env) {
    env.DB.exec("CREATE TABLE IF NOT EXISTS visits (id INTEGER PRIMARY KEY, path TEXT, n REAL)");
    const u = new URL(request.url);
    if (u.pathname === "/add") {
      const r = env.DB.exec("INSERT INTO visits (path, n) VALUES (?, ?)", u.pathname, 1.5);
      return Response.json(r);
    }
    if (u.pathname === "/tx") {
      env.DB.exec("BEGIN");
      env.DB.exec("INSERT INTO visits (path) VALUES ('tx')");
      throw new Error("abandon the transaction");
    }
    if (u.pathname === "/attach") {
      try { env.DB.exec("ATTACH DATABASE ? AS x", u.searchParams.get("p")); return new Response("attached"); }
      catch (e) { return new Response("refused: " + e.message); }
    }
    if (u.pathname === "/vacuum") {
      try { env.DB.exec("VACUUM INTO ?", u.searchParams.get("p")); return new Response("vacuumed"); }
      catch (e) { return new Response("refused: " + e.message); }
    }
    if (u.pathname === "/ext") {
      try { env.DB.query("SELECT load_extension('/usr/lib/libz.dylib')"); return new Response("loaded"); }
      catch (e) { return new Response("refused: " + e.message); }
    }
    return Response.json(env.DB.query("SELECT count(*) AS n, sum(n) AS s FROM visits WHERE path = ?", ["/add"])[0]);
  }
}`

func TestDBPersistsAcrossRequestsAndRestart(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "db", map[string]string{"index.js": dbApp}, "index.js", nil)
	for i := 0; i < 3; i++ {
		var r map[string]float64
		f.json(t, "/add", &r)
		if r["changes"] != 1 || r["last_insert_id"] != float64(i+1) {
			t.Fatalf("exec result = %v", r)
		}
	}
	var count struct{ N, S float64 }
	f.json(t, "/count", &count)
	if count.N != 3 || count.S != 4.5 {
		t.Fatalf("count = %+v", count)
	}
	// An abandoned transaction is rolled back after the request.
	if r := f.get(t, "/tx"); r.status != 500 {
		t.Fatalf("tx = %d", r.status)
	}
	f.json(t, "/count", &count)
	if count.N != 3 {
		t.Fatalf("count after abandoned tx = %+v", count)
	}
	if _, err := os.Stat(filepath.Join(f.dataDir, "db.sqlite")); err != nil {
		t.Fatalf("db file: %v", err)
	}

	// Kill the worker: the next request restarts it and the data is still there.
	in := f.inst.(*instance)
	pid := in.pid()
	if err := ostest.Kill(pid); err != nil {
		t.Fatal(err)
	}
	f.logs.waitFor(t, "worker exited unexpectedly")
	f.json(t, "/count", &count)
	if count.N != 3 {
		t.Fatalf("count after restart = %+v", count)
	}
	if in.pid() == pid || in.pid() == 0 {
		t.Fatalf("worker not restarted (pid %d -> %d)", pid, in.pid())
	}
	if !f.logs.find("worker restarted") {
		t.Fatalf("no restart log:\n%s", f.logs)
	}

	// After another crash, concurrent requests share one restart.
	if err := ostest.Kill(in.pid()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for in.pid() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	before := strings.Count(f.logs.String(), "worker restarted")
	var wg sync.WaitGroup
	codes := make(chan int, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(f.srv.URL + "/count")
			if err != nil {
				codes <- 0
				return
			}
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 200 {
			t.Errorf("concurrent request after crash = %d; logs:\n%s", c, f.logs)
		}
	}
	if n := strings.Count(f.logs.String(), "worker restarted") - before; n != 1 {
		t.Errorf("%d restarts for one crash", n)
	}

	// A fresh Start (deploy/restart of flats) sees the same data.
	pid = in.pid()
	f.inst.Stop()
	if _, err := os.Stat(in.sock); !os.IsNotExist(err) {
		t.Fatalf("socket not removed: %v", err)
	}
	if ostest.Alive(pid) {
		t.Fatal("worker still alive after Stop")
	}
	inst2, err := m.Start(context.Background(), f.spec)
	if err != nil {
		t.Fatal(err)
	}
	defer inst2.Stop()
	rec := httptest.NewRecorder()
	inst2.ServeHTTP(rec, httptest.NewRequest("GET", "/count", nil))
	if !strings.Contains(rec.Body.String(), `"n":3`) {
		t.Fatalf("after new Start: %d %q", rec.Code, rec.Body.String())
	}
}

func TestFiles(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "files", map[string]string{"index.js": `
export default {
  async fetch(request, env) {
    const u = new URL(request.url);
    const k = u.searchParams.get("k");
    const out = (v) => Response.json(v);
    const tryIt = (fn) => { try { return { ok: fn() ?? null }; } catch (e) { return { err: e.message }; } };
    switch (u.pathname) {
      case "/put": return out(tryIt(() => env.FILES.put(k, request.body)));
      case "/get": return out(tryIt(() => env.FILES.get(k)));
      case "/del": return out(tryIt(() => env.FILES.delete(k)));
      case "/list": return out(tryIt(() => env.FILES.list(k || "")));
      case "/big": return out(tryIt(() => env.FILES.put("big", "x".repeat(10 * 1024 * 1024 + 1))));
    }
    return new Response("?", { status: 404 });
  }
}`}, "index.js", nil)
	type res struct {
		OK  any    `json:"ok"`
		Err string `json:"err"`
	}
	call := func(method, path, body string) res {
		t.Helper()
		r := f.do(t, method, path, body)
		var v res
		if err := json.Unmarshal([]byte(r.body), &v); err != nil {
			t.Fatalf("%s: %d %q", path, r.status, r.body)
		}
		return v
	}
	for _, kv := range [][2]string{{"notes/a.txt", "alpha"}, {"notes/b.txt", "beta"}, {"top", "t"}, {"unicode/한글.txt", "ok"}} {
		if v := call("POST", "/put?k="+kv[0], kv[1]); v.Err != "" {
			t.Fatalf("put %s: %s", kv[0], v.Err)
		}
	}
	if v := call("GET", "/get?k=notes/a.txt", ""); v.OK != "alpha" {
		t.Fatalf("get = %+v", v)
	}
	if v := call("GET", "/get?k=missing", ""); v.OK != nil || v.Err != "" {
		t.Fatalf("get missing = %+v", v)
	}
	if v := call("GET", "/list?k=notes/", ""); fmt.Sprint(v.OK) != "[notes/a.txt notes/b.txt]" {
		t.Fatalf("list = %+v", v)
	}
	if v := call("GET", "/list", ""); fmt.Sprint(v.OK) != "[notes/a.txt notes/b.txt top unicode/한글.txt]" {
		t.Fatalf("list all = %+v", v)
	}
	if v := call("GET", "/del?k=notes/a.txt", ""); v.OK != true {
		t.Fatalf("del = %+v", v)
	}
	if v := call("GET", "/get?k=notes/a.txt", ""); v.OK != nil {
		t.Fatalf("get after del = %+v", v)
	}
	// Traversal and malformed keys are rejected.
	secret := filepath.Join(f.root, "outside.txt")
	os.WriteFile(secret, []byte("outside"), 0o644)
	for _, k := range []string{"../outside.txt", "../../outside.txt", "a/../../outside.txt", "/etc/passwd", "a//b", "a\\..\\b", ".", "..", "x/./y", "", "a\x00b"} {
		for _, op := range []string{"/get", "/put", "/del"} {
			v := call("POST", op+"?k="+urlQuery(k), "pwned")
			if v.Err == "" || !strings.Contains(v.Err, "invalid key") {
				t.Errorf("%s %q = %+v; want invalid key", op, k, v)
			}
		}
	}
	if b, _ := os.ReadFile(secret); string(b) != "outside" {
		t.Fatalf("outside file changed: %q", b)
	}
	if v := call("GET", "/big", ""); !strings.Contains(v.Err, "limit") {
		t.Fatalf("big = %+v", v)
	}
	if b, err := os.ReadFile(filepath.Join(f.dataDir, "files", "notes", "b.txt")); err != nil || string(b) != "beta" {
		t.Fatalf("on disk: %q %v", b, err)
	}
}

func urlQuery(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func TestSecretsInEnv(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "env", map[string]string{"index.js": `
export default { fetch(request, env) { return Response.json({ key: env.API_KEY, mode: env.MODE, keys: Object.keys(env).sort() }); } }`},
		"index.js", map[string]string{"API_KEY": "sk-test-123", "MODE": "prod"})
	var v struct {
		Key, Mode string
		Keys      []string
	}
	f.json(t, "/", &v)
	if v.Key != "sk-test-123" || v.Mode != "prod" || !slices.Equal(v.Keys, []string{"API_KEY", "DB", "FILES", "MODE"}) {
		t.Fatalf("env = %+v", v)
	}
}

const limitsApp = `
let hits = 0;
export default {
  async fetch(request, env) {
    hits++;
    const p = new URL(request.url).pathname;
    if (p === "/loop") { for (;;) {} }
    if (p === "/spin-async") { await null; while (true) {} }
    if (p === "/bomb") { const a = []; for (;;) a.push(new Array(100000).fill(1.5)); }
    if (p === "/str") { let s = "x"; for (;;) s = s + s; }
    if (p === "/recurse") { const f = (n) => f(n + 1) + 1; return new Response(String(f(0))); }
    if (p === "/parse") { let x = JSON.parse(request.body); let k = 0; while (Array.isArray(x) && x.length) { x = x[0]; k++; } return new Response(String(k)); }
    if (p === "/depth") { const max = +new URL(request.url).searchParams.get("n"); const f = (n) => n >= max ? 0 : f(n + 1) + 1; return new Response(String(f(0))); }
    return new Response("ok " + hits);
  }
}`

func TestInfiniteLoopTimesOut(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	m.Timeout = DefaultTimeout
	m.Env = append(m.Env, testHandlerLimitEnv+"=1")
	f := mustStart(t, m, "loop", map[string]string{"index.js": limitsApp}, "index.js", nil)
	if r := f.get(t, "/"); r.status != 200 {
		t.Fatalf("warmup = %d", r.status)
	}
	pid := f.inst.(*instance).pid()
	// The worker's timeout must end each loop with a 504. The guard only ends
	// a request that the worker never answers, so that this test fails
	// before the test binary's own deadline. How long after the timeout the
	// 504 may come has no bound here, because a late host stops a handler
	// late: the bound is on the deadline that the worker set.
	guard, cancel := context.WithDeadline(t.Context(), patience(t))
	defer cancel()
	for _, path := range []string{"/loop", "/spin-async"} {
		start := time.Now()
		r := f.doContext(t, guard, "GET", path, "")
		took := time.Since(start)
		t.Logf("%s -> %d after %v", path, r.status, took.Round(time.Millisecond))
		if r.status != http.StatusGatewayTimeout || took < 9*time.Second {
			t.Fatalf("%s = %d %q after %v; want 504, and not before the 10s timeout", path, r.status, r.body, took)
		}
		f.wantHandlerLimit(t, "GET "+path, 10*time.Second)
		if r := f.get(t, "/"); r.status != 200 {
			t.Fatalf("after %s = %d %q", path, r.status, r.body)
		}
	}
	if p := f.inst.(*instance).pid(); p != pid {
		t.Fatalf("the worker process was replaced (%d -> %d); only the JS runtime should be", pid, p)
	}
	f.logs.waitFor(t, "-> 504")
	// A JavaScript runtime also limits each of its calls by itself, which
	// stops a handler when the request's deadline does not. That limit is the
	// worker's timeout too.
	if ms := (&jsVM{w: &worker{spec: workerSpec{TimeoutMS: 1234}}}).engineSpec().TimeoutMS; ms != 1234 {
		t.Fatalf("a runtime of a worker with a timeout of 1234 ms limits its calls to %d ms", ms)
	}
}

func TestMemoryBombAndRecursion(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "bomb", map[string]string{"index.js": limitsApp}, "index.js", nil)
	for _, path := range []string{"/bomb", "/str", "/recurse", "/bomb"} {
		start := time.Now()
		r := f.get(t, path)
		t.Logf("%s -> %d %q after %v", path, r.status, strings.TrimSpace(r.body), time.Since(start).Round(time.Millisecond))
		if r.status < 500 {
			t.Fatalf("%s = %d %q; want 5xx", path, r.status, r.body)
		}
		for i := 0; i < 3; i++ {
			if r := f.get(t, "/"); r.status != 200 {
				t.Fatalf("after %s = %d %q; logs:\n%s", path, r.status, r.body, f.logs)
			}
		}
	}
	maxOK := 0
	for _, n := range []int{100, 300, 1000, 2000, 3000, 4000, 6000, 10000, 20000} {
		if r := f.get(t, fmt.Sprintf("/depth?n=%d", n)); r.status == 200 {
			maxOK = n
		} else {
			break
		}
	}
	t.Logf("JS recursion depth that still works: %d (deeper recursion hits the stack guard -> 500, the runtime is replaced)", maxOK)
	if maxOK < 1000 {
		t.Errorf("recursion depth %d < 1000", maxOK)
	}
	// A visitor-supplied deeply nested JSON body cannot break the flat.
	for _, d := range []int{1000, 200000} {
		r := f.do(t, "POST", "/parse", strings.Repeat("[", d)+strings.Repeat("]", d))
		t.Logf("JSON.parse of %d-deep body -> %d %s", d, r.status, strings.TrimSpace(r.body))
		if d == 1000 && (r.status != 200 || r.body != "999") {
			t.Errorf("1000-deep JSON = %d %q", r.status, r.body)
		}
		if r := f.get(t, "/"); r.status != 200 {
			t.Fatalf("after %d-deep JSON = %d", d, r.status)
		}
	}
	if r := f.get(t, "/"); r.status != 200 {
		t.Fatalf("after depth probe = %d", r.status)
	}
	for _, l := range strings.Split(f.logs.String(), "\n") {
		if strings.Contains(l, "-> 5") {
			t.Logf("log: %.160s", l)
		}
	}
}

func TestSyntaxErrorFailsStart(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	_, err := startFlat(t, m, "bad", map[string]string{"index.js": "export default {\n  fetch(request) {\n    return new Response(\"x\"\n  }\n}\n"}, "index.js", nil)
	if err == nil || !strings.Contains(err.Error(), "SyntaxError") || !strings.Contains(err.Error(), "index.js") {
		t.Fatalf("err = %v", err)
	}
	t.Logf("syntax error: %v", err)
	_, err = startFlat(t, m, "nodefault", map[string]string{"index.js": "export const x = 1;"}, "index.js", nil)
	if err == nil || !strings.Contains(err.Error(), "default export") {
		t.Fatalf("no default: %v", err)
	}
	t.Logf("no default export: %v", err)
	_, err = startFlat(t, m, "nofetch", map[string]string{"index.js": "export default { hello() {} };"}, "index.js", nil)
	if err == nil || !strings.Contains(err.Error(), "fetch") {
		t.Fatalf("no fetch: %v", err)
	}
	_, err = startFlat(t, m, "missing", map[string]string{"index.js": "x"}, "server.js", nil)
	if err == nil || !strings.Contains(err.Error(), "server.js") {
		t.Fatalf("missing entry: %v", err)
	}
	t.Logf("missing entry: %v", err)
	_, err = startFlat(t, m, "throws", map[string]string{"index.js": "throw new Error('top-level failure');\nexport default { fetch() {} };"}, "index.js", nil)
	if err == nil || !strings.Contains(err.Error(), "top-level failure") {
		t.Fatalf("throwing module: %v", err)
	}
}

func TestSandbox(t *testing.T) {
	t.Setenv("FLATS_PARENT_SECRET", "parent-secret-value")
	m := newManager(t)
	// Flat A holds a secret; flat B must not see it.
	mustStart(t, m, "alpha", map[string]string{"index.js": `export default { fetch() { return new Response("a"); } }`},
		"index.js", map[string]string{"ALPHA_SECRET": "alpha-secret-value"})
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	f := mustStart(t, m, "beta", map[string]string{"index.js": `
import * as std from "qjs:std";
import * as os from "qjs:os";
const probe = (fn) => { try { const v = fn(); return v === undefined ? "undefined" : v; } catch (e) { return "threw: " + e.message; } };
export default {
  async fetch(request, env) {
    const q = JSON.parse(request.body);
    const out = {};
    for (const p of q.paths) out["load:" + p] = probe(() => std.loadFile(p));
    const ls = (d) => JSON.stringify(os.readdir(d)[0].filter((n) => n !== "." && n !== "..").sort());
    out.readdirRoot = probe(() => ls("/"));
    out.readdirUp = probe(() => ls("/.."));
    out.readdirDot = probe(() => ls("../.."));
    out.write = probe(() => { const f = std.open("/written.txt", "w"); if (!f) return "no file"; f.puts("x"); f.close(); return "wrote"; });
    out.getenvHome = probe(() => std.getenv("HOME"));
    out.getenvPath = probe(() => std.getenv("PATH"));
    out.getenvParent = probe(() => std.getenv("FLATS_PARENT_SECRET"));
    out.getenvAlpha = probe(() => std.getenv("ALPHA_SECRET"));
    out.envKeys = Object.keys(env).sort().join(",");
    out.globals = ["fetch", "XMLHttpRequest", "WebSocket", "Deno", "process", "require"].map((g) => g + ":" + typeof globalThis[g]).join(",");
    out.osExec = typeof os.exec;
    out.urlGet = probe(() => typeof std.urlGet === "function" ? std.urlGet("http://127.0.0.1:" + q.port + "/") : "absent");
    out.socket = typeof os.socket;
    try { await fetch("http://127.0.0.1:" + q.port + "/"); out.outboundFetch = "allowed"; }
    catch (e) { out.outboundFetch = "refused: " + e.message; }
    try { await import("/etc/passwd"); out.importPasswd = "imported"; } catch (e) { out.importPasswd = "refused"; }
    try { env.DB.exec("ATTACH DATABASE ? AS x", q.attach); out.attach = "attached"; } catch (e) { out.attach = "refused: " + e.message; }
    try { env.DB.exec("VACUUM INTO ?", q.vacuum); out.vacuum = "vacuumed"; } catch (e) { out.vacuum = "refused: " + e.message; }
    try { env.DB.query("SELECT load_extension('x')"); out.ext = "loaded"; } catch (e) { out.ext = "refused: " + e.message; }
    try { out.readfile = JSON.stringify(env.DB.query("SELECT readfile('/etc/passwd') AS x")); } catch (e) { out.readfile = "refused: " + e.message; }
    return Response.json(out);
  }
}`}, "index.js", map[string]string{"BETA_SECRET": "beta"})

	parentFile := filepath.Join(f.root, "parent-file.txt")
	os.WriteFile(parentFile, []byte("parent-file-content"), 0o644)
	// A TCP listener the guest must not be able to reach.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	reached := make(chan struct{}, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			reached <- struct{}{}
			c.Close()
		}
	}()
	paths := []string{"/etc/passwd", "../../../../etc/passwd", "/../etc/passwd", parentFile, "../parent-file.txt", "../../parent-file.txt",
		filepath.Join(cwd, "runtime_test.go"), filepath.Join(home, ".zshrc"), "/index.js"}
	q, _ := json.Marshal(map[string]any{"paths": paths, "port": ln.Addr().(*net.TCPAddr).Port,
		"attach": parentFile, "vacuum": filepath.Join(f.root, "stolen.db")})
	r := f.do(t, "POST", "/", string(q))
	if r.status != 200 {
		t.Fatalf("probe = %d %q; logs:\n%s", r.status, r.body, f.logs)
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		t.Fatalf("%v: %s", err, r.body)
	}
	for k, v := range out {
		t.Logf("%-40s %.120q", k, v)
	}
	for _, p := range paths[:len(paths)-1] {
		if v := out["load:"+p]; v != "" && !strings.HasPrefix(v, "threw") { // "" = JSON null
			t.Errorf("std.loadFile(%q) = %.80q; want null", p, v)
		}
	}
	if !strings.Contains(out["load:/index.js"], "export default") {
		t.Errorf("the flat's own files should be readable read-only: %q", out["load:/index.js"])
	}
	for _, k := range []string{"readdirRoot", "readdirUp", "readdirDot"} {
		if out[k] != `["index.js"]` && out[k] != `[]` {
			t.Errorf("%s = %s; want only the version files", k, out[k])
		}
	}
	if out["readdirRoot"] != `["index.js"]` {
		t.Errorf("readdir / = %s", out["readdirRoot"])
	}
	if out["write"] == "wrote" {
		t.Errorf("guest could write into the version dir")
	}
	if _, err := os.Stat(filepath.Join(f.spec.Dir, "written.txt")); err == nil {
		t.Errorf("written.txt appeared on the host")
	}
	for _, k := range []string{"getenvHome", "getenvPath", "getenvParent", "getenvAlpha"} {
		if out[k] != "undefined" {
			t.Errorf("%s = %q; want undefined", k, out[k])
		}
	}
	if out["envKeys"] != "BETA_SECRET,DB,FILES" {
		t.Errorf("env keys = %q", out["envKeys"])
	}
	if out["globals"] != "fetch:function,XMLHttpRequest:undefined,WebSocket:undefined,Deno:undefined,process:undefined,require:undefined" {
		t.Errorf("globals = %q", out["globals"])
	}
	if !strings.HasPrefix(out["outboundFetch"], "refused:") {
		t.Errorf("outbound fetch reached host: %q", out["outboundFetch"])
	}
	if out["osExec"] != "undefined" || out["socket"] != "undefined" {
		t.Errorf("os.exec %q, os.socket %q", out["osExec"], out["socket"])
	}
	select {
	case <-reached:
		t.Errorf("guest reached a host TCP listener (urlGet = %q)", out["urlGet"])
	case <-time.After(200 * time.Millisecond):
	}
	if out["importPasswd"] != "refused" {
		t.Errorf("import /etc/passwd = %q", out["importPasswd"])
	}
	for _, k := range []string{"attach", "vacuum", "ext", "readfile"} {
		if !strings.HasPrefix(out[k], "refused") {
			t.Errorf("%s = %q; want refused", k, out[k])
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, "stolen.db")); err == nil {
		t.Errorf("VACUUM INTO wrote a host file")
	}
	// The worker process itself has a minimal environment: the dispatch
	// variable and the suite's forwarded image switches.
	wantEnv := append([]string{testWorkerEnv + "=1"}, testImageEnv()...)
	var wantKeys []string
	for _, kv := range wantEnv {
		k, _, _ := strings.Cut(kv, "=")
		wantKeys = append(wantKeys, k)
	}
	if ostest.Windows {
		wantKeys = append(wantKeys, "SYSTEMROOT") // os/exec adds it to every child
	}
	sort.Strings(wantKeys)
	f.logs.waitFor(t, "test-env-keys: ")
	for _, l := range strings.Split(f.logs.String(), "\n") {
		if strings.Contains(l, "test-env-keys: ") && !strings.HasSuffix(l, "test-env-keys: "+strings.Join(wantKeys, ",")) {
			t.Errorf("worker environment is not exactly %v: %s", wantKeys, l)
		}
	}
	if cmd := m.command(); !slices.Equal(cmd.Env, wantEnv) || slices.Contains(cmd.Args, "sk") {
		t.Errorf("worker command env = %v args = %v", cmd.Env, cmd.Args)
	}
	if strings.Contains(f.logs.String(), "alpha-secret-value") || strings.Contains(f.logs.String(), "parent-secret-value") {
		t.Errorf("secret leaked into logs")
	}
}

func TestWebSocketEcho(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "ws", map[string]string{"index.js": `
const peers = new Set();
export default {
  fetch(request) { return new Response("http " + request.method); },
  websocket: {
    open(ws, env) { peers.add(ws); ws.send("welcome " + new URL(ws.url).pathname + " peers=" + peers.size); },
    message(ws, data) {
      if (data === "close") return ws.close(4000, "bye");
      if (data === "broadcast") { for (const p of peers) p.send("all:" + peers.size); return; }
      ws.send("echo:" + data);
    },
    close(ws) { peers.delete(ws); console.log("closed", ws.closeCode); },
  },
}`}, "index.js", nil)
	if r := f.get(t, "/"); r.body != "http GET" {
		t.Fatalf("plain GET = %q", r.body)
	}
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	dial := func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", addr) }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := wsconn.Dial(ctx, dial, addr, "/chat")
	if err != nil {
		t.Fatalf("dial: %v; logs:\n%s", err, f.logs)
	}
	defer a.Close(1006, "")
	a.NetConn().SetDeadline(time.Now().Add(10 * time.Second))
	expect := func(c *wsconn.Conn, want string) {
		t.Helper()
		got, err := c.ReadMessage(MaxWSMessage)
		if err != nil || got != want {
			t.Fatalf("read = %q, %v; want %q; logs:\n%s", got, err, want, f.logs)
		}
	}
	expect(a, "welcome /chat peers=1")
	a.WriteFrame(wsconn.OpText, []byte("hello"))
	expect(a, "echo:hello")
	big := strings.Repeat("é", 40000)
	a.WriteFrame(wsconn.OpText, []byte(big))
	expect(a, "echo:"+big)
	b, err := wsconn.Dial(ctx, dial, addr, "/chat")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(1006, "")
	b.NetConn().SetDeadline(time.Now().Add(10 * time.Second))
	expect(b, "welcome /chat peers=2")
	b.WriteFrame(wsconn.OpText, []byte("broadcast"))
	expect(a, "all:2")
	expect(b, "all:2")
	a.WriteFrame(wsconn.OpText, []byte("close"))
	_, err = a.ReadMessage(MaxWSMessage)
	if ce, ok := err.(*wsconn.CloseError); !ok || ce.Code != 4000 || ce.Reason != "bye" {
		t.Fatalf("close = %v", err)
	}
	f.logs.waitFor(t, "closed 4000")
	// Client-initiated close.
	b.WriteFrame(wsconn.OpClose, []byte{0x03, 0xE8})
	if _, err := b.ReadMessage(MaxWSMessage); err == nil {
		t.Fatal("expected close")
	}
	f.logs.waitFor(t, "closed 1000")
}

func TestWASIHandler(t *testing.T) {
	t.Parallel()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain to build a wasip1 guest")
	}
	src := t.TempDir()
	writeFiles(t, src, map[string]string{
		"go.mod": "module guest\n\ngo 1.24\n",
		"main.go": `package main

import (
	"encoding/json"
 "crypto/rand"
 "net"
	"fmt"
	"os"
	"time"
)

func main() {
	var req struct {
		Method string            ` + "`json:\"method\"`" + `
 Headers map[string]string ` + "`json:\"headers\"`" + `
		URL    string            ` + "`json:\"url\"`" + `
		Body   *string           ` + "`json:\"body\"`" + `
	}
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		fmt.Fprintln(os.Stderr, "bad request:", err)
		os.Exit(2)
	}
	if req.Method == "PUT" {
		for {
		}
	}
	if req.Method == "DELETE" {
		time.Sleep(time.Hour)
	}
	_, ferr := os.ReadFile("/etc/passwd")
 _, dbErr := os.ReadFile(req.Headers["x-probe-db"])
 _, filesErr := os.ReadFile(req.Headers["x-probe-file"])
 conn, netErr := net.DialTimeout("tcp", os.Getenv("PROBE_ADDR"), time.Second)
 if conn != nil { conn.Close() }
 var random [16]byte
 _, randomErr := rand.Read(random[:])
	fmt.Fprintln(os.Stderr, "guest log line")
	json.NewEncoder(os.Stdout).Encode(map[string]any{
		"status":  200,
		"headers": map[string]string{"content-type": "text/plain", "x-guest": "wasi"},
		"body":    fmt.Sprintf("wasi %s %s greeting=%s home=%q fs=%v db=%v files=%v net=%v random=%v clock=%v abi=%q", req.Method, req.URL, os.Getenv("GREETING"), os.Getenv("HOME"), ferr != nil, dbErr != nil, filesErr != nil, netErr != nil, randomErr == nil && random != [16]byte{}, time.Now().Unix() > 0, os.Getenv("DB") + os.Getenv("FILES")),
	})
}
`,
	})
	out := filepath.Join(t.TempDir(), "handler.wasm")
	cmd := exec.Command(goBin, "build", "-o", out, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cannot build a wasip1 guest: %v\n%s", err, b)
	}
	wasm, _ := os.ReadFile(out)
	m := newManager(t)
	m.Timeout = DefaultTimeout
	m.Env = append(m.Env, testHandlerLimitEnv+"=1")
	probeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer probeServer.Close()
	probeAddr := strings.TrimPrefix(probeServer.URL, "http://")
	control, err := net.DialTimeout("tcp", probeAddr, time.Second)
	if err != nil {
		t.Fatalf("parent cannot reach network fixture: %v", err)
	}
	control.Close()
	t0 := time.Now()
	f := mustStart(t, m, "wasi", map[string]string{"handler.wasm": string(wasm)}, "handler.wasm", map[string]string{"GREETING": "hi", "PROBE_ADDR": probeAddr})
	t.Logf("WASI cold start (incl. compile of %d KiB): %v", len(wasm)>>10, time.Since(t0).Round(time.Millisecond))
	// Actual worker data exists and is readable by the parent before the
	// capability probe: absence in the guest cannot mean a missing fixture.
	dbPath := filepath.Join(f.dataDir, "db.sqlite")
	filePath := filepath.Join(f.dataDir, "files", "probe")
	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dbPath, filePath} {
		if err := os.WriteFile(path, []byte("parent-visible fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "parent-visible fixture" {
			t.Fatalf("bad fixture: %v", err)
		}
	}
	r := f.do(t, "GET", "/x?y=1", "", "X-Probe-DB", dbPath, "X-Probe-File", filePath)
	if r.status != 200 || r.header.Get("X-Guest") != "wasi" || !strings.HasPrefix(r.body, "wasi GET http://") ||
		!strings.Contains(r.body, "/x?y=1 greeting=hi home=\"\" fs=true db=true files=true net=true random=true clock=true abi=\"\"") {
		t.Fatalf("wasi = %d %q %v; logs:\n%s", r.status, r.body, r.header, f.logs)
	}
	// WASI handles an Upgrade request as ordinary HTTP; there is no JS
	// WebSocket callback/connection API for a command module.
	if r := f.do(t, "GET", "/", "", "Connection", "Upgrade", "Upgrade", "websocket", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version", "13"); r.status != 200 {
		t.Fatalf("WASI upgrade negotiated unexpectedly: %d", r.status)
	}
	f.logs.waitFor(t, "guest log line")
	lat := measure(t, f, "/x", 50)
	t.Logf("WASI request latency p50 %v", lat)
	// The worker's timeout must end the looping guest with a 504. The guard
	// only ends a request that the worker never answers, so that this test
	// fails before the test binary's own deadline. How long after the timeout
	// the 504 may come has no bound here, because a late host stops a guest
	// late: the bound is on the deadline that the worker set.
	guard, cancel := context.WithDeadline(t.Context(), patience(t))
	defer cancel()
	start := time.Now()
	r = f.doContext(t, guard, "PUT", "/", "x")
	t.Logf("wasi loop -> %d after %v", r.status, time.Since(start).Round(time.Millisecond))
	if r.status != 504 {
		t.Fatalf("wasi loop = %d after %v", r.status, time.Since(start))
	}
	f.wantHandlerLimit(t, "PUT /", 10*time.Second)
	if r := f.get(t, "/"); r.status != 200 {
		t.Fatalf("after loop = %d", r.status)
	}
	// A sleeping guest is stopped by the timeout too (wazero's host sleep
	// ignores the context).
	start = time.Now()
	r = f.doContext(t, guard, "DELETE", "/", "")
	t.Logf("wasi sleep -> %d after %v", r.status, time.Since(start).Round(time.Millisecond))
	if r.status != 504 {
		t.Fatalf("wasi sleep = %d after %v", r.status, time.Since(start))
	}
	f.wantHandlerLimit(t, "DELETE /", 10*time.Second)
	if r := f.get(t, "/"); r.status != 200 {
		t.Fatalf("after sleep = %d", r.status)
	}
}

func measure(t *testing.T, f *flat, path string, n int) time.Duration {
	t.Helper()
	d := make([]time.Duration, n)
	for i := range d {
		start := time.Now()
		if r := f.get(t, path); r.status != 200 {
			t.Fatalf("%s = %d", path, r.status)
		}
		d[i] = time.Since(start)
	}
	slices.Sort(d)
	return d[n/2]
}

func TestLatencyAndConcurrency(t *testing.T) {
	m := newManager(t)
	files := map[string]string{"index.js": `
let n = 0;
export default {
  async fetch(request, env) {
    n++;
    if (request.url.endsWith("/db")) { env.DB.exec("CREATE TABLE IF NOT EXISTS t (x)"); env.DB.exec("INSERT INTO t VALUES (?)", n); return Response.json(env.DB.query("SELECT count(*) AS c FROM t")[0]); }
    if (request.url.includes("/hold/")) { console.log("hold " + request.url.split("/hold/")[1] + " began"); while (env.FILES.get("go") === null) {} return new Response("held"); }
    return new Response("ok");
  }
}`}
	t0 := time.Now()
	f := mustStart(t, m, "perf", files, "index.js", nil)
	cold := time.Since(t0)
	first := time.Now()
	f.get(t, "/")
	t.Logf("cold start (Start until ready): %v; first request %v", cold.Round(time.Millisecond), time.Since(first).Round(time.Microsecond))
	t.Logf("JS request latency p50 via parent proxy: %v", measure(t, f, "/", 200))
	t.Logf("JS request latency p50 with DB insert+query: %v", measure(t, f, "/db", 100))

	// The runtime pool runs as many requests at the same time as it has
	// runtimes. Each request logs that its handler began and stays in it
	// until the file "go" exists. The test writes that file only when it
	// has seen every handler begin, so it sees them all only if they are in
	// their handlers together. A pool that runs fewer at once leaves the
	// others waiting for a runtime until the request timeout, a 504.
	release := func() {
		if err := os.MkdirAll(filepath.Join(f.dataDir, "files"), 0o755); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(filepath.Join(f.dataDir, "files", "go"), []byte("1"), 0o644); err != nil {
			t.Error(err)
		}
	}
	defer release()
	end := patience(t)
	ctx, cancel := context.WithDeadline(t.Context(), end)
	defer cancel()
	ended := make(chan string, DefaultPoolSize)
	for i := range DefaultPoolSize {
		go func() {
			req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/hold/%d", f.srv.URL, i), nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				ended <- err.Error()
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			ended <- fmt.Sprintf("%d %s", resp.StatusCode, b)
		}()
	}
	began := func() (n int) {
		for i := range DefaultPoolSize {
			if f.logs.find(fmt.Sprintf("hold %d began", i)) {
				n++
			}
		}
		return n
	}
	start := time.Now()
	for began() < DefaultPoolSize {
		select {
		case e := <-ended:
			t.Fatalf("a request ended with %d of %d in their handlers, before the test let them go: %s (after %s)", began(), DefaultPoolSize, e, waited(start, end))
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Logf("%d requests were in their handlers together after %v", DefaultPoolSize, time.Since(start).Round(time.Millisecond))
	release()
	for range DefaultPoolSize {
		if e := <-ended; e != "200 held" {
			t.Errorf("held request: %s", e)
		}
	}
	// Many concurrent DB writers.
	var wg2 sync.WaitGroup
	fail := make(chan string, 40)
	for i := 0; i < 40; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			resp, err := http.Get(f.srv.URL + "/db")
			if err != nil {
				fail <- err.Error()
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				fail <- string(b)
			}
		}()
	}
	wg2.Wait()
	close(fail)
	for e := range fail {
		t.Errorf("concurrent db: %s; logs:\n%s", e, f.logs)
	}
}

func TestStopWhileServing(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "stop", map[string]string{"index.js": `export default { fetch() { return new Response("ok"); } }`}, "index.js", nil)
	if r := f.get(t, "/"); r.status != 200 {
		t.Fatal(r.status)
	}
	in := f.inst.(*instance)
	pid := in.pid()
	in.Stop()
	if ostest.Alive(pid) {
		t.Fatalf("worker %d still running after Stop", pid)
	}
	if r := f.get(t, "/"); r.status != http.StatusServiceUnavailable {
		t.Fatalf("after Stop = %d", r.status)
	}
	in.Stop() // idempotent
}

const hardeningApp = `
import * as os from "qjs:os";
import * as std from "qjs:std";
export default {
  async fetch(request, env) {
    const u = new URL(request.url);
    const p = u.pathname;
    if (p === "/sleep") { os.sleep(60000); return new Response("slept"); }
    if (p === "/timer") { await new Promise((r) => os.setTimeout(r, 60000)); return new Response("timer"); }
    if (p === "/sqlloop") return Response.json(env.DB.query("WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT count(*) AS n FROM c"));
    if (p === "/exit") std.exit(3);
    if (p === "/sql") {
      try { return new Response("ok: " + JSON.stringify(env.DB.query(request.body))); }
      catch (e) { return new Response("refused: " + e.message); }
    }
    return new Response("ok");
  }
}`

// Sleeps (os.sleep, os.setTimeout) and long SQL statements are stopped by the
// request timeout like busy loops; wazero's host sleep ignores the context.
func TestTimeoutStopsSleepsAndSQL(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	m.Timeout = 2 * time.Second
	f := mustStart(t, m, "sleepy", map[string]string{"index.js": hardeningApp}, "index.js", nil)
	for _, c := range []struct {
		path   string
		status int
	}{{"/sleep", 504}, {"/timer", 504}, {"/sqlloop", 504}, {"/exit", 500}} {
		start := time.Now()
		done := make(chan result, 1)
		go func() {
			req, _ := http.NewRequest("GET", f.srv.URL+c.path, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- result{}
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			done <- result{resp.StatusCode, resp.Header, string(b)}
		}()
		select {
		case r := <-done:
			t.Logf("%s -> %d after %v", c.path, r.status, time.Since(start).Round(time.Millisecond))
			if r.status != c.status {
				t.Errorf("%s = %d %q; want %d", c.path, r.status, r.body, c.status)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: no answer after 10s with a 2s timeout", c.path)
		}
		if r := f.get(t, "/"); r.status != 200 {
			t.Fatalf("after %s = %d", c.path, r.status)
		}
	}
}

func TestSQLiteHardening(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "sqlhard", map[string]string{"index.js": hardeningApp}, "index.js", nil)
	tmp := t.TempDir()
	sql := func(q string) string {
		t.Helper()
		r := f.do(t, "POST", "/sql", q)
		if r.status != 200 {
			t.Fatalf("%s = %d %q", q, r.status, r.body)
		}
		return r.body
	}
	refused := []string{
		"PRAGMA temp_store_directory = '" + tmp + "'",
		`PRAGMA "Temp_Store_Directory" = '` + tmp + "'",
		"PRAGMA data_store_directory = '" + tmp + "'",
		"PRAGMA max_page_count = 1000000000",
		`PRAGMA main."journal_mode" = DELETE`,
		"PRAGMA temp_store = FILE",
		"SELECT randomblob(1000000000)",
		"SELECT zeroblob(100000000)",
		"UPDATE sqlite_dbpage SET data = zeroblob(4096) WHERE pgno = 1",
	}
	sql("CREATE TABLE IF NOT EXISTS t (x)")
	for _, q := range refused {
		if r := sql(q); !strings.HasPrefix(r, "refused") {
			t.Errorf("%s = %.200s; want refused", q, r)
		}
	}
	if r := sql("PRAGMA writable_schema = ON"); strings.HasPrefix(r, "ok") {
		if r := sql("UPDATE sqlite_schema SET sql = 'x' WHERE name = 't'"); !strings.HasPrefix(r, "refused") {
			t.Errorf("schema update under writable_schema = %q; want refused (defensive mode)", r)
		}
	}
	sql("PRAGMA hard_heap_limit = 0")
	sql("PRAGMA hard_heap_limit = 100000000000")
	want := fmt.Sprintf(`ok: [{"hard_heap_limit":%d}]`, sqliteHeapLimit)
	if r := sql("PRAGMA hard_heap_limit"); r != want {
		t.Errorf("hard_heap_limit = %q; want %q (it can only be lowered)", r, want)
	}
	for q, w := range map[string]string{"PRAGMA temp_store": `ok: [{"temp_store":2}]`, "PRAGMA trusted_schema": `ok: [{"trusted_schema":0}]`} {
		if r := sql(q); r != w {
			t.Errorf("%s = %q; want %q", q, r, w)
		}
	}
	if r := sql("SELECT length(zeroblob(1000000)) AS n"); r != `ok: [{"n":1000000}]` {
		t.Errorf("1 MB blob = %q", r)
	}
}

// wazero's directory mount follows symlinks, so a symlink in the version
// files would expose a host file: the worker refuses to start.
func TestVersionSymlinkRefused(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	os.WriteFile(outside, []byte("OUTSIDE-SECRET"), 0o644)
	root := t.TempDir()
	dir := filepath.Join(root, "v")
	writeFiles(t, dir, map[string]string{"index.js": `import * as std from "qjs:std";
export default { fetch() { return new Response(String(std.loadFile("/link.txt"))); } }`})
	if err := ostest.Symlink(t, outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Skip(err)
	}
	l := &logs{}
	inst, err := m.Start(context.Background(), core.RuntimeSpec{Flat: "sym", Version: 1, Dir: dir, Entry: "index.js", DataDir: filepath.Join(root, "data"), Log: l.add})
	if err == nil {
		defer inst.Stop()
		rec := httptest.NewRecorder()
		inst.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		t.Fatalf("started with a symlink in the version files; GET / = %d %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(err.Error(), "link.txt") {
		t.Fatalf("err = %v", err)
	}
}

// A worker that fails to start leaves no socket behind.
func TestFailedStartRemovesSocket(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	glob := filepath.Join(m.DataDir, "run", "w*.sock")
	before, _ := filepath.Glob(glob)
	if _, err := startFlat(t, m, "bad", map[string]string{"index.js": "syntax error here {"}, "index.js", nil); err == nil {
		t.Fatal("expected a start error")
	}
	if after, _ := filepath.Glob(glob); len(after) != len(before) {
		t.Fatalf("sockets before %v, after %v", before, after)
	}
}

// A visitor that stops reading must not stall the websocket runtime that
// serves every other connection of the flat (closing its connection used to
// wait for the blocked writer).
func TestWebSocketSlowClient(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "wsslow", map[string]string{"index.js": `
export default {
  fetch() { return new Response("http"); },
  websocket: {
    open(ws) { ws.send("welcome"); },
    message(ws, data) {
      if (data !== "flood") return ws.send("echo:" + data);
      const chunk = "x".repeat(65536);
      for (let i = 0; i < 2000; i++) { try { ws.send(chunk); } catch (e) { return; } }
    },
  },
}`}, "index.js", nil)
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	dial := func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", addr) }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	slow, err := wsconn.Dial(ctx, dial, addr, "/")
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close(1006, "")
	if m, err := slow.ReadMessage(MaxWSMessage); err != nil || m != "welcome" {
		t.Fatalf("welcome = %q %v", m, err)
	}
	slow.WriteFrame(wsconn.OpText, []byte("flood")) // and never read again
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	other, err := wsconn.Dial(ctx, dial, addr, "/")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(1006, "")
	other.NetConn().SetDeadline(time.Now().Add(20 * time.Second))
	if m, err := other.ReadMessage(MaxWSMessage); err != nil || m != "welcome" {
		t.Fatalf("other welcome = %q %v", m, err)
	}
	other.WriteFrame(wsconn.OpText, []byte("hi"))
	if m, err := other.ReadMessage(MaxWSMessage); err != nil || m != "echo:hi" {
		t.Fatalf("other echo = %q %v", m, err)
	}
	took := time.Since(start)
	t.Logf("other connection served in %v while a client stalled", took.Round(time.Millisecond))
	// Events run one at a time, so the other connection waits for the flood
	// handler itself (seconds under -race), which is fine. The defect was the
	// handler blocking until its timeout, after which the websocket runtime
	// was replaced and every connection closed with 1011 (checked above).
	if f.logs.find("websocket message handler") {
		t.Errorf("the flood handler failed (it must not block on the slow peer):\n%s", f.logs)
	}
}

func TestCryptoAndForwardedScheme(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	f := mustStart(t, m, "cryptoflat", map[string]string{
		"index.js": `
export default {
  async fetch(request, env) {
    const a = crypto.getRandomValues(new Uint8Array(16));
    const b = crypto.getRandomValues(new Uint32Array(4));
    return Response.json({ uuid: crypto.randomUUID(), a: Array.from(a), b: Array.from(b), url: request.url });
  }
}`,
	}, "index.js", nil)
	r := f.do(t, "GET", "/x", "", "X-Forwarded-Proto", "https")
	var out struct {
		UUID string `json:"uuid"`
		A    []int  `json:"a"`
		B    []int  `json:"b"`
		URL  string `json:"url"`
	}
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		t.Fatalf("body %q: %v", r.body, err)
	}
	if len(out.UUID) != 36 || out.UUID[14] != '4' || len(out.A) != 16 || len(out.B) != 4 {
		t.Fatalf("crypto output %+v", out)
	}
	zero := 0
	for _, v := range out.A {
		if v == 0 {
			zero++
		}
	}
	if zero == 16 {
		t.Fatal("random bytes are all zero")
	}
	if !strings.HasPrefix(out.URL, "https://") {
		t.Fatalf("forwarded https scheme lost: %s", out.URL)
	}
	r2 := f.get(t, "/x")
	var out2 struct {
		UUID string `json:"uuid"`
	}
	json.Unmarshal([]byte(r2.body), &out2)
	if out2.UUID == out.UUID {
		t.Fatal("randomUUID repeated")
	}
}
