package heaptest

import (
	"runtime"
	"runtime/debug"
	"sync/atomic"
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

var heldSink []byte

// TestSamplerReadsTheRuntime runs the snapshot that production samples take,
// with readStats left nil: heap allocated between two snapshots shows in both
// TotalAlloc and HeapAlloc, and a sample counts heap held across it.
func TestSamplerReadsTheRuntime(t *testing.T) {
	const size = 1 << 20
	s := NewSampler(Settled())
	start := s.snapshot(false)
	heldSink = make([]byte, 3*size)
	end := s.snapshot(true)
	if end.TotalAlloc-start.TotalAlloc < 3*size {
		t.Errorf("TotalAlloc moved %d across a %d-byte allocation", end.TotalAlloc-start.TotalAlloc, 3*size)
	}
	if end.HeapAlloc < 3*size {
		t.Errorf("HeapAlloc %d with %d bytes live", end.HeapAlloc, 3*size)
	}
	if !s.Sample() {
		t.Fatal("a sample with nothing else allocating was skipped")
	}
	growth, _ := s.Result()
	heldSink = nil
	if growth.Net < 3*size*9/10 {
		t.Errorf("net growth %d with %d bytes held across the sample, below 90%% of them", growth.Net, 3*size)
	}
}

var churnSink, windowSink []byte

// TestCollectedHeapSamplerCountsHeldHeapNotChurn checks that heap held across
// samples counts in full, and the garbage another goroutine allocates between
// them does not. Garbage allocated inside a sample's window that dies before
// the collection marks it is subtracted from the reading although it never
// survived the collection, which would lower the reading below what is held.
// So the churn allocates only while it holds the sampler's lock, which Sample
// holds from its first snapshot to its second, and the test fails if the churn
// ever takes the lock while a window is open.
func TestCollectedHeapSamplerCountsHeldHeapNotChurn(t *testing.T) {
	oldGC := debug.SetGCPercent(20)
	defer debug.SetGCPercent(oldGC)
	const held, block, churnBudget = 3 << 20, 64 << 10, 1 << 20
	s := NewSampler(Settled())
	var open atomic.Bool
	s.readStats = func(end bool) runtime.MemStats {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		open.Store(!end)
		return m
	}
	stop, churned := make(chan struct{}), make(chan struct{})
	inWindow := 0
	go func() {
		defer close(churned)
		for {
			select {
			case <-stop:
				return
			default:
				s.mu.Lock()
				if open.Load() {
					inWindow++
				}
				churnSink = make([]byte, block)
				s.mu.Unlock()
			}
		}
	}()
	stopTimer := s.Every(2 * time.Millisecond)
	var blocks [][]byte
	for range held / block {
		blocks = append(blocks, make([]byte, block))
	}
	for range 5 {
		s.Sample()
		time.Sleep(10 * time.Millisecond)
	}
	runtime.KeepAlive(blocks)
	periodic, usable := stopTimer()
	close(stop)
	<-churned
	churnSink = nil
	growth, skipped := s.Result()
	t.Logf("periodic samples=%d usable=%d skipped=%d net growth=%d raw growth=%d", periodic, usable, skipped, growth.Net, growth.Raw)
	if inWindow > 0 {
		t.Errorf("the churn took the sampler's lock %d times while a sample's window was open", inWindow)
	}
	if growth.Net < held*9/10 {
		t.Errorf("net growth %d with %d bytes held across samples, below 90%% of them", growth.Net, held)
	}
	if growth.Net > held+churnBudget {
		t.Errorf("net growth %d counts the churn's garbage: over the %d bytes held by more than %d", growth.Net, held, churnBudget)
	}
}

// TestCollectedHeapSamplerSubtractsWindowAllocation checks that heap allocated
// inside a sample's window does not count as growth, though it is still live
// when the sample reads the heap, and that Sample holds the sampler's lock
// when it takes each snapshot. Each window allocates 2 MiB, right after its
// first snapshot, that stays live until the next window replaces it.
func TestCollectedHeapSamplerSubtractsWindowAllocation(t *testing.T) {
	const allocated, budget = 2 << 20, 1 << 20
	s := NewSampler(Settled())
	s.readStats = func(end bool) runtime.MemStats {
		if s.mu.TryLock() {
			s.mu.Unlock()
			t.Error("a sample took a snapshot without the sampler's lock")
		}
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		if !end {
			windowSink = make([]byte, allocated)
		}
		return m
	}
	stopTimer := s.Every(2 * time.Millisecond)
	usable := 0
	for range 5 {
		if s.Sample() {
			usable++
		}
		time.Sleep(10 * time.Millisecond)
	}
	periodic, periodicUsable := stopTimer()
	windowSink = nil
	usable += periodicUsable
	growth, skipped := s.Result()
	t.Logf("samples=%d usable=%d skipped=%d net growth=%d raw growth=%d", periodic+5, usable, skipped, growth.Net, growth.Raw)
	if usable == 0 {
		t.Fatalf("none of %d samples was usable", periodic+5)
	}
	if growth.Raw < allocated*9/10 {
		t.Fatalf("raw growth %d below 90%% of the %d bytes live at the end of each window", growth.Raw, allocated)
	}
	if growth.Net > budget {
		t.Errorf("net growth %d counts the %d bytes allocated inside each window; the budget is %d", growth.Net, allocated, budget)
	}
}
