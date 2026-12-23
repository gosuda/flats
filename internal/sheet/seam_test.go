package sheet

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A test sets and clears the hooks of an instance while the writer runs
// its maintenance tick and a person's actions, which read them (technical
// design, section 22.3). Under the race detector, a hook that is a plain
// field fails this test.
func TestSeamsAreSafeToSetWhileTheWriterTicks(t *testing.T) {
	e := start(t, func(o *Options) { o.tick = time.Millisecond })
	e.in.mu.Lock()
	p := e.in.undoPool()
	// Every undo payload goes to a scratch file, past the pool's fault.
	p.entryMax = -1
	e.in.mu.Unlock()

	alice := e.person("Alice")
	ops := [2]string{e.setOp("A1", "1"), e.setOp("A1", "2")}
	var applied atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	defer func() {
		close(stop)
		wg.Wait()
	}()
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			ack, err := alice.try(e.seq(), ops[i%2])
			if err != nil {
				t.Errorf("action %d: %v", i, err)
				return
			}
			if status(ack) == "applied" {
				applied.Add(1)
			}
		}
	})

	var hooks, faults, deadlines, writes, marks atomic.Int64
	set := func() {
		e.in.hook.set(func(string) { hooks.Add(1) })
		e.in.fault.set(func() error {
			faults.Add(1)
			return nil
		})
		e.in.deadline.set(func(*txn) func() bool {
			deadlines.Add(1)
			return func() bool { return false }
		})
		p.fault.set(func(op string) error {
			if op == "write" {
				writes.Add(1)
			}
			return nil
		})
		p.markWork.set(func(n int) { marks.Add(int64(n)) })
	}
	unset := func() {
		e.in.hook.set(nil)
		e.in.fault.set(nil)
		e.in.deadline.set(nil)
		p.fault.set(nil)
		p.markWork.set(nil)
	}
	counts := []struct {
		name string
		n    *atomic.Int64
	}{{"hook", &hooks}, {"commit fault", &faults}, {"deadline", &deadlines}, {"payload write", &writes}, {"applied action", &applied}}
	deadline := time.Now().Add(10 * time.Second)
	for round := 1; ; round++ {
		set()
		time.Sleep(200 * time.Microsecond)
		unset()
		time.Sleep(200 * time.Microsecond)
		var none []string
		for _, c := range counts {
			if c.n.Load() == 0 {
				none = append(none, c.name)
			}
		}
		if len(none) == 0 {
			t.Logf("%d rounds; %d mark units counted", round, marks.Load())
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %d rounds in 10 s, none counted: %s", round, strings.Join(none, ", "))
		}
	}
}
