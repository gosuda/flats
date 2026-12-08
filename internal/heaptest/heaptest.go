// Package heaptest measures the heap that code keeps reachable while it runs,
// for memory tests.
package heaptest

import (
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// checkpoint is the output interval at which a Writer samples.
const checkpoint = 64 << 10

// Growth is the peak growth of one measurement over its baseline. Net is what
// growth checks use; Raw is the plain post-collection reading, logged so that
// a failure can be attributed.
type Growth struct {
	Net, Raw, Baseline uint64
}

// Sampler records the peak heap that survives a forced collection, net of the
// bytes allocated while each sample ran. Work running beside a sample keeps
// allocating during the collection, and CPU contention lengthens it, so the
// plain reading counts that allocation as growth. The net reading is a lower
// bound: a structure counts from the first sample that starts while it exists,
// and one that lives and dies within a single sample is not counted. Garbage
// allocated inside a sample's window and freed by its collection is subtracted
// all the same, so the reading falls below what was held by that much.
type Sampler struct {
	mu       sync.Mutex
	baseline uint64
	net, raw uint64
	skipped  int
	written  atomic.Uint64
	// readStats, when a test of this package sets it, takes each sample's two
	// snapshots in place of runtime.ReadMemStats; end is false for the first,
	// which opens the sample's window, and true for the second, which closes it.
	readStats func(end bool) runtime.MemStats
}

// NewSampler returns a sampler that measures growth over baseline, usually
// the value of Settled.
func NewSampler(baseline uint64) *Sampler {
	return &Sampler{baseline: baseline, net: baseline, raw: baseline}
}

// Sample forces a collection and records the heap that survived it. It
// reports false when the sample was skipped because the allocation while it
// ran reached the heap.
func (s *Sampler) Sample() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := s.snapshot(false)
	runtime.GC()
	end := s.snapshot(true)
	return s.record(start, end)
}

// snapshot reads the memory statistics at one end of a sample's window.
func (s *Sampler) snapshot(end bool) runtime.MemStats {
	if s.readStats != nil {
		return s.readStats(end)
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m
}

// record takes the snapshots before and after one forced collection; Sample
// calls it with s.mu held.
func (s *Sampler) record(start, end runtime.MemStats) bool {
	s.raw = max(s.raw, end.HeapAlloc)
	net, ok := netHeap(start.TotalAlloc, end.TotalAlloc, end.HeapAlloc)
	if !ok {
		s.skipped++
		return false
	}
	s.net = max(s.net, net)
	return true
}

// Every samples on a timer until the returned function is called; that
// function returns the number of timer samples and how many of them were not
// skipped.
func (s *Sampler) Every(interval time.Duration) func() (timer, usable int) {
	stop, joined := make(chan struct{}), make(chan struct{})
	var timer, usable int
	go func() {
		defer close(joined)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				timer++
				if s.Sample() {
					usable++
				}
			}
		}
	}()
	return func() (int, int) {
		close(stop)
		<-joined
		return timer, usable
	}
}

// Writer returns a writer that takes a sample before the first write and
// before each write that crosses a 64 KiB boundary of all bytes written
// through the sampler's writers, then writes to out. The writer waits for the
// sample, so the code writing through it holds still while it runs.
func (s *Sampler) Writer(out io.Writer) io.Writer {
	return writer{s: s, out: out}
}

type writer struct {
	s   *Sampler
	out io.Writer
}

func (w writer) Write(p []byte) (int, error) {
	after := w.s.written.Add(uint64(len(p)))
	if crossesCheckpoint(after-uint64(len(p)), after) {
		w.s.Sample()
	}
	return w.out.Write(p)
}

// crossesCheckpoint reports whether a write that takes the bytes written from
// before to after is the first one or crosses a 64 KiB boundary.
func crossesCheckpoint(before, after uint64) bool {
	return before == 0 || before/checkpoint != after/checkpoint
}

// Result returns the peak growth and the number of samples skipped because
// the allocation during them reached the heap.
func (s *Sampler) Result() (Growth, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Growth{Net: s.net - s.baseline, Raw: s.raw - s.baseline, Baseline: s.baseline}, s.skipped
}

// netHeap subtracts the bytes allocated between two MemStats snapshots from
// the heap in the later one. It reports false when that allocation reaches the
// heap, which leaves no usable value.
func netHeap(totalBefore, totalAfter, heapAfter uint64) (uint64, bool) {
	during := totalAfter - totalBefore
	if during >= heapAfter {
		return 0, false
	}
	return heapAfter - during, true
}

// Settled returns the heap after two collections; the second releases pool
// victims.
func Settled() uint64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}
