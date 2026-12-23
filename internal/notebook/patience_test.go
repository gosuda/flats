package notebook

import (
	"context"
	"runtime"
	"testing"
	"time"
)

// ranOut fails the test because the wait that what names lasted until
// livePatience. The stacks of all goroutines show where the work that the
// test waited for is parked.
func ranOut(t *testing.T, what string) {
	t.Helper()
	stacks := make([]byte, 1<<16)
	n := runtime.Stack(stacks, true)
	for n == len(stacks) {
		stacks = make([]byte, 2*len(stacks))
		n = runtime.Stack(stacks, true)
	}
	t.Fatalf("%s: the patient wait ran out, which ends before the test deadline and within 30 minutes; goroutines:\n%s", what, stacks[:n])
}

// await receives from ch, waiting until livePatience. what is the failure of
// a wait that runs out.
func await[T any](t *testing.T, ch <-chan T, what string) (v T) {
	t.Helper()
	wait := time.NewTimer(time.Until(livePatience(t)))
	defer wait.Stop()
	select {
	case v = <-ch:
	case <-wait.C:
		ranOut(t, what)
	}
	return v
}

// patientContext is the test's context with livePatience as its deadline,
// for a call that must return however slow the host is. A call that does not
// returns the context's error, and the caller's failure names the call.
func patientContext(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithDeadline(t.Context(), livePatience(t))
}
