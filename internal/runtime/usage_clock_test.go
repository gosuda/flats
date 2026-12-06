//go:build !windows

package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// testUsageClockEnv makes a test worker follow each usage line it writes
// with its process CPU clock (usageClockWriter).
const testUsageClockEnv = "FLATS_TEST_USAGE_CLOCK"

// usageClockSlack bounds how far an idle worker's CPU clock, read right after
// a sample, may be above that sample.
const usageClockSlack = time.Millisecond

func init() {
	if os.Getenv(testWorkerEnv) == "1" && os.Getenv(testUsageClockEnv) == "1" {
		stderrLog.w = usageClockWriter{stderrLog.w}
	}
}

// usageClockWriter follows each usage line with "usage-clock cpu_ns=N
// clock_ns=M": the line's CPU and the process CPU clock, which test code
// reads right after the line is written, not the sampler. It runs under the
// childLog's lock, so no other line comes between the two.
type usageClockWriter struct{ w io.Writer }

func (u usageClockWriter) Write(b []byte) (int, error) {
	n, err := u.w.Write(b)
	var m childMsg
	if err == nil && json.Unmarshal(b, &m) == nil && m.T == "usage" && m.CPU != nil {
		if clock, ok := processClock(); ok {
			line, _ := json.Marshal(childMsg{T: "log", Level: "info", Msg: fmt.Sprintf("usage-clock cpu_ns=%d clock_ns=%d", *m.CPU, clock)})
			u.w.Write(append(line, '\n'))
		}
	}
	return n, err
}

// usageClock parses the usage-clock lines logged so far.
func (l *logs) usageClock(t *testing.T) [][2]int64 {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var pairs [][2]int64
	for _, s := range l.lines {
		_, rest, ok := strings.Cut(s, "usage-clock ")
		if !ok {
			continue
		}
		var cpu, clock int64
		if _, err := fmt.Sscanf(rest, "cpu_ns=%d clock_ns=%d", &cpu, &clock); err != nil {
			t.Fatalf("bad usage-clock line %q: %v", s, err)
		}
		pairs = append(pairs, [2]int64{cpu, clock})
	}
	return pairs
}

// The CPU a worker reports is its process CPU clock, and the parent passes it
// on unchanged. Test code in the worker reads the clock right after each usage
// line: no sample is above the clock read after it, while the worker idles the
// smallest distance over five samples is within usageClockSlack, and the sink
// holds each figure the worker wrote, less the CPU before its spec.
func TestWorkerUsageMatchesProcessClock(t *testing.T) {
	m := newManager(t)
	m.UsageInterval = 50 * time.Millisecond
	m.Env = append(m.Env, testUsageClockEnv+"=1")
	sink := &recSink{}
	f := mustStart(t, m, "usage", map[string]string{"server.js": usageFlat}, "server.js", nil, withUsageSink(sink))
	p := currentProc(t, f.inst.(*instance))
	sink.wait(t, "first sample", isSample)
	for range 2 {
		if r := f.get(t, "/burn"); r.status != 200 {
			t.Fatalf("burn %d", r.status)
		}
	}
	// A line taken during the last burn may still be in flight: skip two.
	idle := len(f.logs.usageClock(t)) + 2
	var pairs [][2]int64
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if pairs = f.logs.usageClock(t); len(pairs) >= idle+5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d usage-clock lines, want %d", len(pairs), idle+5)
		}
	}
	// The parent handles a usage line before the log line after it, so each
	// pair's sample is in the sink by now: the sink must hold every figure
	// the worker wrote, less the CPU of the spec acknowledgement, in order.
	// Reading baseCPU is ordered after its write by the sink's lock.
	var got []int64
	for _, e := range sink.all() {
		if e.kind == "sample" && e.id == p.id {
			got = append(got, e.cpu)
		}
	}
	if len(got) < len(pairs) {
		t.Fatalf("%d samples in the sink for %d usage lines", len(got), len(pairs))
	}
	for i, pr := range pairs {
		if got[i] != pr[0]-p.baseCPU {
			t.Fatalf("sink sample %d is %v, want the %v the worker wrote less %v", i, time.Duration(got[i]), time.Duration(pr[0]), time.Duration(p.baseCPU))
		}
	}
	minGap, maxGap := int64(math.MaxInt64), int64(0)
	for i, pr := range pairs {
		if pr[0] > pr[1] {
			t.Fatalf("sample CPU %v above the CPU clock %v read after it", time.Duration(pr[0]), time.Duration(pr[1]))
		}
		if i >= idle && i < idle+5 {
			minGap, maxGap = min(minGap, pr[1]-pr[0]), max(maxGap, pr[1]-pr[0])
		}
	}
	t.Logf("%d pairs; idle samples %v to %v below the CPU clock %v (slack %v)",
		len(pairs), time.Duration(minGap), time.Duration(maxGap), time.Duration(pairs[idle+4][1]), usageClockSlack)
	if time.Duration(minGap) > usageClockSlack {
		t.Fatalf("idle samples %v or more below the CPU clock read after them, want at most %v", time.Duration(minGap), usageClockSlack)
	}
}

// processClock is the process CPU clock (CLOCK_PROCESS_CPUTIME_ID) in ns.
func processClock() (int64, bool) {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &ts) != nil {
		return 0, false
	}
	return ts.Nano(), true
}
