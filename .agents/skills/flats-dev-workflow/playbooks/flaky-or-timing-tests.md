# Playbook: flaky or timing-sensitive tests

Use with the normal stages, for a flaky test and for a new or changed test whose
assertion depends on elapsed time, the CPU time of a process, a heap reading
or byte budget, the state or number of a port, a host capacity, or values
derived from random ids. A flaky test is a defect report: find the cause
before changing the test.

## Prevent

- [ ] Host capacities. Size a test from what it sets, not from what the host
  provides. Socket buffers, CPU count and memory differ between runners and
  change with them; set them in the harness when the assertion depends on them.
- [ ] Ports. Decide that a listener is closed from the object that owns it,
  never by dialling, binding or requesting its address again: once a port is
  free, the operating system can hand it to a test running beside it. Ask the
  listener through `SyscallConn()` and its `Control` method: once the listener
  is closed, `Control` returns an error matching `net.ErrClosed`, and the call
  does not disturb a listener that is still serving. For a listener type that
  has `SetDeadline` but not `SyscallConn`, `Accept` after a past `SetDeadline`
  returns `net.ErrClosed` once closed and a timeout while open; use it only
  after the close, because the deadline also stops a live server's `Accept`.
  For a wrapper, check the `*net.TCPListener` underneath, or hand the code a
  listener the test owns. Let the code bind port 0
  and report its address, or hand it an
  open listener, instead of reserving a port number for it to bind later. A
  close path that starts `http.Server.Serve` in a goroutine must also close the
  listener itself, because `Shutdown` closes only the listeners that `Serve` has
  already registered.
- [ ] Time. Wait for the condition with a deadline instead of reading once or
  comparing elapsed time, and keep elapsed-time tests serial (see
  [test-parallelism](test-parallelism.md)). When two limits race, for example a
  queue cap and a write deadline, make the one the test exercises win with
  margin: lower it, or raise or make configurable the other one.
- [ ] CPU time. A busy loop that runs for a fixed wall-clock time gets whatever
  share of a CPU the scheduler gives it, so it does not use a known amount of
  CPU time. Do not expect CPU time from a wall-clock burn. Repeat the work until
  the reported figure shows it, with a deadline. The deadline sets the lowest
  CPU share the test survives: 200 ms of CPU in 20 seconds is about 1% of a CPU.
  Check the figure against an account the test reads itself: from above against
  the process's exit status (`ProcessState.UserTime() + SystemTime()`), and from
  below against an account read at the moment of the figure, such as the process
  CPU clock read right after the sample. The exit status also counts the
  shutdown and the kernel's teardown of the process, so it cannot bound a figure
  from below. Linux estimates the split between user and system time from clock
  ticks, so a process can read 0 system time there: compare the sum of user and
  system time, never one part alone. In `internal/runtime`,
  `TestWorkerReportsUsage` and `TestWorkerUsageMatchesProcessClock` check a
  worker's samples this way, and `TestServerFlatUsageEndToEnd` compares the
  flat's metrics with what the runtime reported to core.
- [ ] Heap. A `HeapAlloc` reading taken without a collection counts garbage
  up to the collector's heap goal, and the goal grows with everything else the
  process holds, so a bound on it depends on the tests that ran before.
  Collect in each sample. Confirming a breach with a collection, as the
  whole-read ceiling does, only bounds the peak: what the code released
  before that sample is gone, so it cannot show that a value was held.
  A collected reading is a lower bound: a value that lives and dies between
  two samples is not counted, so sample on a timer as well as at the points
  where the code waits. A heap reading taken while other goroutines
  allocate counts their allocation, and contention changes how much.
  Subtract the bytes allocated during the sample, as `heaptest.Sampler` in
  `internal/heaptest` does. The Markdown retained-memory paragraph of the
  [CI baseline](../../../../docs/gates.md#pull-request-baseline) and the
  paragraphs after it describe the readings.
- [ ] Random values. When an assertion depends on random ids, derive a bound
  that holds for every assignment, or pin the ids.
- [ ] Closing a review finding. The evidence depends on the kind. For random
  values, give the bound and why it holds for every assignment. For ports and
  host capacities, show that the assertion no longer depends on them. For time,
  CPU time and heap, give a contention run and its measured margin. A local
  run does not close an effect seen only on CI; CI's own values do (see
  Diagnose).
- [ ] Contention run. Run the affected test or subtest at least 20 times at
  `GOMAXPROCS=2` beside busy loops, twice the CPU count, and record the result
  and the margin from the verbose output; check that it shows the test ran 20
  times. In a container with a CPU limit, pass `LOOPS` set to twice that limit
  in the block's environment, as in `LOOPS=8 bash -c '...'`. The
  block runs in bash from any shell and bounds the run with `-test.timeout`. Its
  loops stop on pass, failure and interrupt, and end by themselves when the
  shell is killed; a killed shell leaves the test binary running until it ends
  or times out, and leaves the binary's temporary directory behind. For a flake
  seen in a `race` lane, build with `go test -race -c`. Where the temporary
  directory is mounted noexec, the binary cannot start; give `mktemp -d` a
  directory that allows execution:

  ```sh
  bash -c '
    pkg=./internal/PKG test="^TestName$"
    dir=$(mktemp -d) pids=
    cleanup() {
      trap "" INT TERM HUP
      kill $pids 2>/dev/null
      rm -f "$dir/pkg.test"
      rmdir "$dir"
    }
    trap cleanup EXIT
    trap "exit 130" INT TERM HUP
    go test -c -o "$dir/pkg.test" "$pkg" || exit
    for i in $(seq "${LOOPS:-$(( $(getconf _NPROCESSORS_ONLN) * 2 ))}"); do
      (while kill -0 $$; do :; done) 2>/dev/null & pids="$pids $!"
    done
    (cd "$pkg" && GOMAXPROCS=2 exec "$dir/pkg.test" -test.v -test.timeout=30m \
      -test.run "$test" -test.count=20) &
    pids="$pids $!"
    wait $!
  '
  ```

## Reproduce

- [ ] Record the failing test, package, commit, OS and CI job.
- [ ] Linux-only races (for example `SQLITE_BUSY`) may not reproduce on macOS.
  Reproduce in a Linux container with a fixed CPU count, the module cache
  mounted read-only and `GOPROXY=off`, so every run uses the same inputs.
- [ ] Build the test binary with `go test -c` and run it from the package
  directory: tests read `testdata/` by relative path.
- [ ] To compare two commits, interleave their runs in the same container.
  Separate runs on a shared machine are too noisy to compare.
- [ ] Record machine load (`uptime`) with every local timing failure. Check for
  other test or build processes first, and never stop a process you did not
  start.

## Diagnose

- [ ] A budget failure can be a real regression. Do not raise a budget until
  you know what got slower and why.
- [ ] A passing `go test` run does not print `t.Logf` output, so CI margins are
  invisible. Before calling a failure an outlier, log every sample on CI (a
  draft PR runs the CI workflow) and look at the distribution. To read a
  passing test's values, push a throwaway branch on which the test fails on
  purpose after it logs them, run CI on it with `gh workflow run CI --ref
  BRANCH` (a pull request does not run the `race` and `notebook-memory` jobs),
  rerun its job for more samples, and delete the branch afterwards. Pushing the
  branch and dispatching CI need the user's authorization.
- [ ] For parallel runs, read `go test -json` pause/cont events to see what ran
  alongside the failing test before blaming parallelism.
- [ ] When several tests of the `windows` job stall at one time, look at the
  clock before the test. The step prints the boot time of the runner in a log
  line that begins with `the runner booted at`. The system drive of a hosted
  runner can stall flushes for a while at a fixed time after the boot
  ([Current state](../../../../docs/spec/windows-support.md#current-state) has
  the measurement). Measure the time of a flushed write beside the test before
  you change the test, and keep test data below `RUNNER_TEMP`, as the job
  does.
- [ ] When timing matters locally, run the CI shards one at a time
  (`scripts/ci-test.sh <shard>`) or `go test -p 1 ./...`. A local
  `go test ./...` runs the runtime and docs packages at once.

## Fix

- [ ] When disk latency is not what a test measures, the docs budget shard
  already moves test data to tmpfs. Follow the same pattern: set both `TMPDIR`
  and `GOTMPDIR` (`t.TempDir` prefers `GOTMPDIR`), and only for the test binary
  through `go test -exec`, because tmpfs may be mounted noexec. See the
  `docs-budget` case in [`scripts/ci-test.sh`](../../../../scripts/ci-test.sh).
- [ ] Keep elapsed-time tests serial, following the rule above each package's
  `TestMain` (see [test-parallelism](test-parallelism.md)).
- [ ] Test the fix with the same reproduction: the same container, the same
  number of runs, and both commits interleaved.

Related: [CI baseline](../../../../docs/gates.md#pull-request-baseline).
