package runtime

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/bundle"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/ostest"
	"github.com/gosuda/flats/internal/store"
	"github.com/gosuda/flats/internal/wsconn"
)

type usageEvent struct {
	kind       string // started, sample, exited
	id         uint64
	cpu, mem   int64
	memOK      bool
	unexpected bool
}

// recSink records what a runtime reports to a core.UsageSink.
type recSink struct {
	mu     sync.Mutex
	events []usageEvent
}

func (s *recSink) add(e usageEvent) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
}
func (s *recSink) Started(id uint64) { s.add(usageEvent{kind: "started", id: id}) }
func (s *recSink) Sample(id uint64, cpu, mem int64, memOK bool) {
	s.add(usageEvent{kind: "sample", id: id, cpu: cpu, mem: mem, memOK: memOK})
}
func (s *recSink) Exited(id uint64, cpu int64, unexpected bool) {
	s.add(usageEvent{kind: "exited", id: id, cpu: cpu, unexpected: unexpected})
}

func (s *recSink) all() []usageEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]usageEvent(nil), s.events...)
}

func (s *recSink) last(kind string) (usageEvent, bool) {
	evs := s.all()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].kind == kind {
			return evs[i], true
		}
	}
	return usageEvent{}, false
}

func (s *recSink) count(kind string, id uint64) int {
	n := 0
	for _, e := range s.all() {
		if e.kind == kind && e.id == id {
			n++
		}
	}
	return n
}

func (s *recSink) wait(t *testing.T, what string, cond func(usageEvent) bool) usageEvent {
	t.Helper()
	return s.waitAfter(t, 0, what, cond)
}

// waitAfter waits for an event after the first n.
func (s *recSink) waitAfter(t *testing.T, n int, what string, cond func(usageEvent) bool) usageEvent {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range s.all()[n:] {
			if cond(e) {
				return e
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s in %+v", what, s.all())
	return usageEvent{}
}

// settledMemory waits a few sample intervals without requests and returns
// the lowest memory sampled meanwhile, with the number of events so far:
// the Go runtime returns freed memory to the system in the background.
func (s *recSink) settledMemory(wait time.Duration) (int64, int) {
	n := len(s.all())
	time.Sleep(wait)
	evs := s.all()
	low := int64(-1)
	for _, e := range evs[n:] {
		if e.kind == "sample" && (low < 0 || e.mem < low) {
			low = e.mem
		}
	}
	return low, len(evs)
}

// checkOrder asserts each process's events: started first, samples with
// non-decreasing CPU, then at most one exit whose CPU is not below them.
func (s *recSink) checkOrder(t *testing.T) {
	t.Helper()
	type state struct {
		started, exited bool
		cpu             int64
	}
	procs := map[uint64]*state{}
	for _, e := range s.all() {
		p := procs[e.id]
		switch e.kind {
		case "started":
			if p != nil {
				t.Fatalf("process %d started twice", e.id)
			}
			procs[e.id] = &state{started: true}
		case "sample", "exited":
			if p == nil || p.exited {
				t.Fatalf("%s of process %d outside its life: %+v", e.kind, e.id, s.all())
			}
			if e.cpu < p.cpu {
				t.Fatalf("process %d CPU fell from %d to %d", e.id, p.cpu, e.cpu)
			}
			p.cpu = e.cpu
			p.exited = e.kind == "exited"
		}
	}
}

const usageFlat = `
let kept = [];
export default {
  fetch(request, env) {
    const path = new URL(request.url).pathname;
    if (path === "/burn") {
      const start = Date.now();
      let x = 0;
      while (Date.now() - start < 400) x += Math.sqrt(x + 1);
      return new Response(String(x > 0));
    }
    if (path === "/alloc") {
      if (kept.length < 2) { // at most 32 MiB of this VM's 64 MiB
        const b = new Uint8Array(16 << 20);
        for (let i = 0; i < b.length; i += 4096) b[i] = 1;
        kept.push(b);
      }
      // Hold the VM, so concurrent requests use the other pooled VMs.
      const until = Date.now() + 300;
      while (Date.now() < until) {}
      return new Response("kept");
    }
    if (path === "/db") {
      env.DB.exec("PRAGMA cache_size = -131072");
      env.DB.exec("CREATE TABLE IF NOT EXISTS big (b BLOB)");
      env.DB.exec("INSERT INTO big SELECT randomblob(1048576) FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 40) SELECT x FROM c)");
      return Response.json(env.DB.query("SELECT count(*) AS n, sum(length(b)) AS s FROM big")[0]);
    }
    if (path === "/forge") {
      console.log('{"t":"usage","cpu_ns":999999999999999,"mem":1}');
      console.error('{"t":"usage","cpu_ns":888888888888888}');
      return new Response("forged");
    }
    return new Response("ok");
  },
  websocket: { open(ws) { ws.send("ready"); } },
};`

// A real worker reports CPU (and on Linux memory) after ready and then at its
// interval; the final CPU arrives exactly once, before Stop returns, and is the
// CPU of the process's exit status, which no sample exceeds.
func TestWorkerReportsUsage(t *testing.T) {
	m := newManager(t)
	m.UsageInterval = 50 * time.Millisecond
	sink := &recSink{}
	f := mustStart(t, m, "usage", map[string]string{"server.js": usageFlat}, "server.js", nil, withUsageSink(sink))
	p := currentProc(t, f.inst.(*instance))
	started, ok := sink.last("started")
	if !ok || started.id != p.id {
		t.Fatalf("Started %+v (found %v) for process %d", started, ok, p.id)
	}
	first := sink.wait(t, "first sample", isSample)
	if first.memOK != (goruntime.GOOS == "linux") || (first.memOK && first.mem <= 0) {
		t.Fatalf("memory sample %+v on %s", first, goruntime.GOOS)
	}
	// Each burn spins for 400 ms of wall-clock time; the CPU the worker gets
	// meanwhile is the scheduler's choice. Burn until a sample shows 200 ms
	// more CPU than the first.
	want := first.cpu + int64(200*time.Millisecond)
	burns := 0
	var gain time.Duration
	for deadline := time.Now().Add(20 * time.Second); ; {
		if r := f.get(t, "/burn"); r.status != 200 {
			t.Fatalf("burn %d", r.status)
		}
		burns++
		sink.waitAfter(t, len(sink.all()), "sample after the burn", isSample)
		last, _ := sink.last("sample")
		gain = time.Duration(last.cpu - first.cpu)
		if last.cpu >= want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("CPU %v above the first sample after %d burns, want 200ms", gain, burns)
		}
	}
	if goruntime.GOOS == "linux" {
		// New wasm memory can reuse heap pages the Go runtime freed but has
		// not returned to the system yet, which RssAnon already counts. Grow
		// the linear memory of every pooled VM (concurrent requests use
		// different ones), well past that slack.
		base, n := sink.settledMemory(500 * time.Millisecond)
		for range 2 {
			var wg sync.WaitGroup
			for range DefaultPoolSize {
				wg.Add(1)
				go func() {
					defer wg.Done()
					res, err := http.Get(f.srv.URL + "/alloc")
					if err != nil || res.StatusCode != 200 {
						t.Errorf("alloc %v %v", res, err)
						return
					}
					res.Body.Close()
				}()
			}
			wg.Wait()
		}
		sink.waitAfter(t, n, "memory of the wasm allocations", func(e usageEvent) bool {
			return e.kind == "sample" && e.mem >= base+48<<20
		})
		base, n = sink.settledMemory(500 * time.Millisecond)
		if r := f.get(t, "/db"); r.status != 200 {
			t.Fatalf("db %d %s; logs:\n%s", r.status, r.body, f.logs)
		}
		sink.waitAfter(t, n, "memory of the SQLite cache", func(e usageEvent) bool {
			return e.kind == "sample" && e.mem >= base+24<<20
		})
	}
	// Flat code cannot forge a usage line: its output arrives as logs.
	if r := f.get(t, "/forge"); r.status != 200 {
		t.Fatalf("forge %d", r.status)
	}
	f.logs.waitFor(t, "888888888888888")
	time.Sleep(150 * time.Millisecond)
	for _, e := range sink.all() {
		if e.cpu >= 888888888888888 || (e.kind == "sample" && e.memOK && e.mem == 1) {
			t.Fatalf("a logged line was parsed as a sample: %+v", e)
		}
	}
	f.inst.Stop()
	exit, ok := sink.last("exited")
	if !ok || exit.id != started.id || exit.unexpected || sink.count("exited", started.id) != 1 {
		t.Fatalf("exit %+v", exit)
	}
	// Stop returned after the process was waited for: its exit status is the
	// kernel's account of its CPU, which no sample the worker took of itself
	// can exceed, and which is the final CPU.
	total, ps := exitStatusCPU(t, p)
	last, top := sink.lastAndTop(p.id)
	t.Logf("%d burns gained %v; exit status %v, %v above the last sample (user %v, system %v)",
		burns, gain, time.Duration(total), time.Duration(total-last), ps.UserTime(), ps.SystemTime())
	if top > total {
		t.Fatalf("sample CPU %v above the %v of the exit status", time.Duration(top), time.Duration(total))
	}
	if exit.cpu != total {
		t.Fatalf("exit CPU %v, want the %v of the exit status", time.Duration(exit.cpu), time.Duration(total))
	}
	if st := f.inst.(*instance).WorkerState(); st != core.WorkerStopped {
		t.Fatalf("state %q", st)
	}
	sink.checkOrder(t)
}

func isSample(e usageEvent) bool { return e.kind == "sample" }

// currentProc is the instance's worker process.
func currentProc(t *testing.T, in *instance) *proc {
	t.Helper()
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.p == nil {
		t.Fatal("no worker process")
	}
	return in.p
}

// exitStatusCPU is the CPU of p's exit status since its spec. The caller has
// seen p.done closed, which follows Wait and the last read of p's stderr.
func exitStatusCPU(t *testing.T, p *proc) (int64, *os.ProcessState) {
	t.Helper()
	ps := p.cmd.ProcessState
	if ps == nil {
		t.Fatal("no exit status")
	}
	return (ps.UserTime() + ps.SystemTime()).Nanoseconds() - p.baseCPU, ps
}

// lastAndTop are the last and the highest CPU sampled for process id.
func (s *recSink) lastAndTop(id uint64) (last, top int64) {
	for _, e := range s.all() {
		if e.kind == "sample" && e.id == id {
			last, top = e.cpu, max(top, e.cpu)
		}
	}
	return last, top
}

// An invalid sample is dropped; the next valid one still counts.
func TestInvalidUsageSamplesAreDropped(t *testing.T) {
	t.Parallel()
	sink := &recSink{}
	m := &Manager{Logf: t.Logf}
	in := &instance{m: m, spec: core.RuntimeSpec{Flat: "x", Usage: sink}}
	p := &proc{id: 7}
	n := func(v int64) *int64 { return &v }
	in.usage(p, childMsg{T: "usage", CPU: n(100), Mem: n(10)})
	in.usage(p, childMsg{T: "usage", CPU: n(50)})              // decreasing
	in.usage(p, childMsg{T: "usage"})                          // no CPU
	in.usage(p, childMsg{T: "usage", CPU: n(200), Mem: n(-1)}) // negative memory
	in.usage(p, childMsg{T: "usage", CPU: n(-1)})              // negative CPU
	in.usage(p, childMsg{T: "usage", CPU: n(300)})
	var got []string
	for _, e := range sink.all() {
		got = append(got, fmt.Sprintf("%d/%d/%t", e.cpu, e.mem, e.memOK))
	}
	if strings.Join(got, " ") != "100/10/true 300/0/false" || !p.badUsageSeen || p.lastCPU != 300 {
		t.Fatalf("%v", got)
	}
}

// A crashed worker's exit is unexpected; its restart is a new process on the
// same sink, and the instance reports backoff until it runs again.
func TestWorkerCrashAndRestartUsage(t *testing.T) {
	m := newManager(t)
	m.UsageInterval = 50 * time.Millisecond
	sink := &recSink{}
	f := mustStart(t, m, "usage", map[string]string{"server.js": usageFlat}, "server.js", nil, withUsageSink(sink))
	in := f.inst.(*instance)
	if st := in.WorkerState(); st != core.WorkerRunning {
		t.Fatalf("state %q", st)
	}
	first, _ := sink.last("started")
	if err := ostest.Kill(in.pid()); err != nil {
		t.Fatal(err)
	}
	exit := sink.wait(t, "exit of the killed worker", func(e usageEvent) bool { return e.kind == "exited" && e.id == first.id })
	if !exit.unexpected {
		t.Fatalf("a crash was reported as expected: %+v", exit)
	}
	deadline := time.Now().Add(5 * time.Second)
	for in.pid() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := in.WorkerState(); st != core.WorkerBackoff {
		t.Fatalf("state after crash %q", st)
	}
	if r := f.get(t, "/"); r.status != 200 {
		t.Fatalf("restart %d", r.status)
	}
	again, _ := sink.last("started")
	if again.id == first.id || in.WorkerState() != core.WorkerRunning {
		t.Fatalf("restart %+v state %q", again, in.WorkerState())
	}
	f.inst.Stop()
	if e, _ := sink.last("exited"); e.id != again.id || e.unexpected {
		t.Fatalf("stop %+v", e)
	}
	sink.checkOrder(t)
}

// A document's sleep and wake stop and start processes on the same sink;
// neither is an unexpected exit, and its state reads without waking it.
func TestManagedDocsUsageAndState(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"server.js": usageFlat})
	sink := &recSink{}
	clock := new(docsTestClock)
	clock.nanos.Store(time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	m := newManager(t)
	in, err := m.Start(t.Context(), core.RuntimeSpec{Flat: "docs-usage", Version: 1, Dir: dir, Entry: "server.js", DataDir: t.TempDir(), ManagedDocs: true, Lazy: true, Now: clock.now, Log: (&logs{}).add, Usage: sink})
	if err != nil {
		t.Fatal(err)
	}
	d := in.(*docsInstance)
	defer d.Stop()
	if st := d.WorkerState(); st != core.WorkerSleeping || len(sink.all()) != 0 {
		t.Fatalf("lazy %q %+v", st, sink.all())
	}
	readyDocsForTest(t, d).Release()
	if st := d.WorkerState(); st != core.WorkerRunning {
		t.Fatalf("awake %q", st)
	}
	first, _ := sink.last("started")
	clock.add(3 * time.Minute)
	q, ok := d.TryQuiesce(clock.now(), 2*time.Minute)
	if !ok {
		t.Fatal("no quiescence")
	}
	if st := d.WorkerState(); st != core.WorkerQuiescing {
		t.Fatalf("draining %q", st)
	}
	done := docsTransition(d)
	q.Suspend(true)
	waitDocsSignal(t, done)
	if st := d.WorkerState(); st != core.WorkerSleeping {
		t.Fatalf("asleep %q", st)
	}
	if e, ok := sink.last("exited"); !ok || e.id != first.id || e.unexpected {
		t.Fatalf("sleep exit %+v", e)
	}
	readyDocsForTest(t, d).Release()
	second, _ := sink.last("started")
	if second.id == first.id {
		t.Fatal("wake reused the process id")
	}
	d.Stop()
	if st := d.WorkerState(); st != core.WorkerStopped {
		t.Fatalf("stopped %q", st)
	}
	if e, _ := sink.last("exited"); e.id != second.id || e.unexpected || sink.count("exited", second.id) != 1 {
		t.Fatalf("stop exit %+v", e)
	}
	sink.checkOrder(t)
}

// capturedNet is a private network that hands its handlers to the test.
type capturedNet struct {
	mu    sync.Mutex
	hosts map[string]http.Handler
}

func (n *capturedNet) Serve(_ context.Context, host string, h http.Handler, _ bool) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hosts[host] = h
	return n.URL(host), nil
}
func (n *capturedNet) Stop(host string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.hosts, host)
	return nil
}
func (n *capturedNet) URL(host string) string { return "http://" + host + ".test" }
func (n *capturedNet) Status() core.NetStatus { return core.NetStatus{Kind: "captured", Enabled: true} }
func (n *capturedNet) Close() error           { return nil }
func (n *capturedNet) handler(host string) http.Handler {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.hosts[host]
}

// usageTee records what the runtime reports to each sink core gives it.
// Every call is forwarded and recorded under one lock: a total read before a
// core figure is at most that figure, and one read after it is at least it.
type usageTee struct {
	mu      sync.Mutex
	cpu     map[core.UsageSink]map[uint64]int64 // latest CPU of each process, its final CPU once it exited
	samples map[core.UsageSink]int
}

type teeSink struct {
	t    *usageTee
	next core.UsageSink
}

func (s teeSink) Started(id uint64) {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	s.next.Started(id)
	s.t.cpu[s.next][id] = 0
}

func (s teeSink) Sample(id uint64, cpu, mem int64, memOK bool) {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	s.next.Sample(id, cpu, mem, memOK)
	procs := s.t.cpu[s.next]
	procs[id] = max(procs[id], cpu)
	s.t.samples[s.next]++
}

func (s teeSink) Exited(id uint64, cpu int64, unexpected bool) {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	s.next.Exited(id, cpu, unexpected)
	procs := s.t.cpu[s.next]
	procs[id] = max(procs[id], cpu)
}

// total is the CPU the runtime reported to sink over all its processes, and
// the number of samples it sent there.
func (t *usageTee) total(sink core.UsageSink) (cpu int64, samples int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.cpu[sink] {
		cpu += c
	}
	return cpu, t.samples[sink]
}

// teeRuntime is the Manager with every usage sink core passes it wrapped in
// the tee, and a record of the instances it started.
type teeRuntime struct {
	*Manager
	tee    *usageTee
	mu     sync.Mutex
	starts []teeStart
}

type teeStart struct {
	inst core.Instance
	sink core.UsageSink
}

func (r *teeRuntime) Start(ctx context.Context, spec core.RuntimeSpec) (core.Instance, error) {
	sink := spec.Usage
	if sink != nil {
		r.tee.mu.Lock()
		if r.tee.cpu[sink] == nil {
			r.tee.cpu[sink] = map[uint64]int64{}
		}
		r.tee.mu.Unlock()
		spec.Usage = teeSink{r.tee, sink}
	}
	inst, err := r.Manager.Start(ctx, spec)
	if err == nil {
		r.mu.Lock()
		r.starts = append(r.starts, teeStart{inst, sink})
		r.mu.Unlock()
	}
	return inst, err
}

// liveSink is the sink of the one started instance still running.
func (r *teeRuntime) liveSink(t *testing.T) core.UsageSink {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var live []core.UsageSink
	for _, s := range r.starts {
		if sr, ok := s.inst.(core.StateReporter); ok && sr.WorkerState() == core.WorkerRunning && s.sink != nil {
			live = append(live, s.sink)
		}
	}
	if len(live) != 1 {
		t.Fatalf("%d running instances with a usage sink among %d starts, want 1", len(live), len(r.starts))
	}
	return live[0]
}

// End to end: a server flat's live route counts a WebSocket upgrade through
// the runtime's reverse proxy as a 101 stream, and the CPU its real worker
// reports to the live sink is the CPU of the flat's metrics.
func TestServerFlatUsageEndToEnd(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "flats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	pn := &capturedNet{hosts: map[string]http.Handler{}}
	m := newManager(t)
	m.UsageInterval = 50 * time.Millisecond
	rt := &teeRuntime{Manager: m, tee: &usageTee{cpu: map[core.UsageSink]map[uint64]int64{}, samples: map[core.UsageSink]int{}}}
	svc, err := core.New(ctx, core.Config{DataDir: dir, Store: st, Private: pn, Runtime: rt, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if _, err := svc.SaveVersion(ctx, "app", []bundle.File{{Path: "flats.json", Data: []byte(`{"kind":"server","entry":"server.js"}`)}, {Path: "server.js", Data: []byte(usageFlat)}}, core.SaveMeta{}, core.ViaAPI); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Publish(ctx, "app", 0, "", core.ViaAPI)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Decide(ctx, res.Approval.ID, true); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Deploy(ctx, "app", 1, core.ViaAPI)
	var p *core.PendingApproval
	if !errors.As(err, &p) {
		t.Fatal(err)
	}
	if _, err := svc.Decide(ctx, p.Approval.ID, true); err != nil {
		t.Fatal(err)
	}
	h := pn.handler("app")
	if h == nil {
		t.Fatal("no private route")
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	metrics := func() core.FlatMetrics {
		for _, f := range svc.Metrics().Flats {
			if f.Slug == "app" {
				return f
			}
		}
		t.Fatal("no series")
		return core.FlatMetrics{}
	}
	live := rt.liveSink(t)
	// The CPU a wall-clock burn gets is the scheduler's choice: burn until
	// the runtime has reported 200 ms to the live sink.
	burns := 0
	for deadline := time.Now().Add(20 * time.Second); ; {
		cpu, n := rt.tee.total(live)
		if cpu >= int64(200*time.Millisecond) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%v reported to the live sink after %d burns, want 200ms", time.Duration(cpu), burns)
		}
		if r, err := http.Get(srv.URL + "/burn"); err != nil || r.StatusCode != 200 {
			t.Fatal(r, err)
		} else {
			r.Body.Close()
		}
		burns++
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if _, k := rt.tee.total(live); k > n {
				break
			}
			if time.Now().After(end) {
				t.Fatal("no sample after the burn")
			}
		}
	}
	addr := strings.TrimPrefix(srv.URL, "http://")
	ws, err := wsconn.Dial(ctx, func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", addr) }, addr, "/ws")
	if err != nil {
		t.Fatal(err)
	}
	// The worker answers the open with "ready". The deadline only ends a
	// read that no answer comes to, before the test binary's own deadline.
	opened, end := time.Now(), patience(t)
	ws.NetConn().SetDeadline(end)
	if msg, err := ws.ReadMessage(MaxWSMessage); err != nil || msg != "ready" {
		t.Fatalf("%q %v after %s", msg, err, waited(opened, end))
	}
	during := metrics()
	if during.OpenStreams != 1 || during.Requests[core.RoutePrivate][core.Class1xx] != 1 || during.Requests[core.RoutePrivate][core.Class2xx] != uint64(burns) || during.DurationCount != uint64(burns) {
		t.Fatalf("during the WebSocket %+v after %d burns", during, burns)
	}
	ws.Close(1006, "")
	<-ws.Done()
	deadline := time.Now().Add(10 * time.Second)
	for metrics().OpenStreams != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// The flat's CPU is what the runtime reported to its live sink. Read the
	// tee before and after the metrics, again if a report arrived meanwhile.
	var after core.FlatMetrics
	var reported int64
	for settle := time.Now().Add(10 * time.Second); ; {
		before, _ := rt.tee.total(live)
		after = metrics()
		if again, _ := rt.tee.total(live); again == before {
			reported = before
			break
		}
		if time.Now().After(settle) {
			t.Fatal("usage reports never paused")
		}
	}
	want := float64(reported) / 1e9
	t.Logf("%d burns; %v reported to the live sink; CPUSeconds %v", burns, time.Duration(reported), after.CPUSeconds)
	if math.Abs(after.CPUSeconds-want) > 1e-9 {
		t.Fatalf("CPUSeconds %v, want the %v seconds reported to the live sink", after.CPUSeconds, want)
	}
	if after.OpenStreams != 0 || after.DurationCount != uint64(burns) || !after.HasWorker || after.State != core.WorkerRunning {
		t.Fatalf("after %+v", after)
	}
	if after.MemoryOK != (goruntime.GOOS == "linux") {
		t.Fatalf("memory measured %t on %s", after.MemoryOK, goruntime.GOOS)
	}
}

// A worker whose startup fails is an unexpected exit, whether it exits on its
// own first or is killed after reporting the failure.
func TestFailedStartupIsUnexpectedExit(t *testing.T) {
	m := newManager(t)
	root := t.TempDir()
	dir := filepath.Join(root, "versions", "1")
	writeFiles(t, dir, map[string]string{"server.js": `throw new Error("broken at load");`})
	sink := &recSink{}
	spec := core.RuntimeSpec{Flat: "broken", Version: 1, Dir: dir, Entry: "server.js", DataDir: filepath.Join(root, "data"), Log: (&logs{}).add, Usage: sink}
	if inst, err := m.Start(context.Background(), spec); err == nil {
		inst.Stop()
		t.Fatal("a flat that throws at load started")
	}
	ev, ok := sink.last("exited")
	if !ok || !ev.unexpected {
		t.Fatalf("exit event %+v (found %v), want unexpected", ev, ok)
	}
}
