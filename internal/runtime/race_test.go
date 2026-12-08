//go:build race

package runtime

// raceEnabled reports a -race build, whose instrumentation makes a worker's
// teardown many times slower than a real one.
const raceEnabled = true
