package heaptest

import (
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

func TestCollectedNetHeap(t *testing.T) {
	for _, test := range []struct {
		name                               string
		totalBefore, totalAfter, heapAfter uint64
		want                               uint64
		ok                                 bool
	}{
		{"no allocation in the window", 1000, 1000, 600, 600, true},
		{"allocation below the heap", 1000, 1400, 600, 200, true},
		{"allocation equal to the heap", 1000, 1600, 600, 0, false},
		{"allocation above the heap", 1000, 1700, 600, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := netHeap(test.totalBefore, test.totalAfter, test.heapAfter)
			if got != test.want || ok != test.ok {
				t.Fatalf("netHeap(%d, %d, %d) = %d, %t; want %d, %t", test.totalBefore, test.totalAfter, test.heapAfter, got, ok, test.want, test.ok)
			}
		})
	}
}

func TestCollectedHeapSamplerRecord(t *testing.T) {
	snapshot := func(total, heap uint64) runtime.MemStats {
		return runtime.MemStats{TotalAlloc: total, HeapAlloc: heap}
	}
	s := NewSampler(1000)
	// 2000 bytes allocated during the collection: the raw peak keeps them, the net peak does not.
	s.record(snapshot(10000, 0), snapshot(12000, 3500))
	// Allocation that reaches the heap leaves no net value; only the raw peak moves.
	s.record(snapshot(12000, 0), snapshot(20000, 7000))
	// A lower sample changes neither peak.
	s.record(snapshot(20000, 0), snapshot(20100, 1200))
	growth, skipped := s.Result()
	if want := (Growth{Net: 500, Raw: 6000, Baseline: 1000}); growth != want || skipped != 1 {
		t.Fatalf("growth = %+v, skipped = %d; want %+v, skipped 1", growth, skipped, want)
	}
	// Samples below the baseline leave both peaks at the baseline.
	low := NewSampler(5000)
	low.record(snapshot(0, 0), snapshot(1000, 3000))
	if growth, _ := low.Result(); growth != (Growth{Baseline: 5000}) {
		t.Fatalf("growth below the baseline = %+v, want none", growth)
	}
}

func TestCheckpoints(t *testing.T) {
	for _, test := range []struct {
		before, after uint64
		want          bool
	}{
		{0, 1, true},
		{1, 65536, true},
		{65536, 65537, false},
		{65537, 196609, true},
		{100, 200, false},
	} {
		if got := crossesCheckpoint(test.before, test.after); got != test.want {
			t.Errorf("crossesCheckpoint(%d, %d) = %t, want %t", test.before, test.after, got, test.want)
		}
	}
}

var churnSink []byte

// TestCollectedHeapSamplerCountsHeldHeapNotChurn checks the runtime figures the
// net reading relies on: heap held across samples counts in full, and garbage
// allocated beside the samples does not count as growth.
func TestCollectedHeapSamplerCountsHeldHeapNotChurn(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		// With one P the churn goroutine allocates past the heap in every
		// sample window, so no sample is usable.
		t.Skip("needs GOMAXPROCS of at least 2")
	}
	oldGC := debug.SetGCPercent(20)
	defer debug.SetGCPercent(oldGC)
	const held, block, churnBudget = 3 << 20, 64 << 10, 1 << 20
	measure := func(hold bool) Growth {
		s := NewSampler(Settled())
		stop, churned := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(churned)
			for {
				select {
				case <-stop:
					return
				default:
					// Allocate only while no sample runs: Sample holds s.mu
					// across its collection window, so churn gated on the same
					// lock never allocates inside a window. A free-running churn
					// keeps allocating through the collection's concurrent phase,
					// and under CPU contention that window stretches until every
					// sample's net reading dips below the held heap (or skips).
					s.mu.Lock()
					churnSink = make([]byte, block)
					s.mu.Unlock()
				}
			}
		}()
		stopTimer := s.Every(2 * time.Millisecond)
		var blocks [][]byte
		if hold {
			for range held / block {
				blocks = append(blocks, make([]byte, block))
			}
		}
		for range 5 {
			s.Sample()
			time.Sleep(10 * time.Millisecond)
		}
		runtime.KeepAlive(blocks)
		periodic, _ := stopTimer()
		close(stop)
		<-churned
		churnSink = nil
		growth, skipped := s.Result()
		t.Logf("hold=%t periodic samples=%d skipped=%d net growth=%d raw growth=%d", hold, periodic, skipped, growth.Net, growth.Raw)
		if samples := periodic + 5; skipped >= samples {
			t.Fatalf("hold=%t: no usable sample, all %d allocated past the heap during their collection", hold, samples)
		}
		return growth
	}
	if got := measure(true); got.Net < held*9/10 {
		t.Errorf("net growth %d with %d bytes held across samples, below 90%% of them", got.Net, held)
	}
	if got := measure(false); got.Net > churnBudget {
		t.Errorf("net growth %d from churn alone, over the %d-byte budget", got.Net, churnBudget)
	}
}
