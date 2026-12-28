# Phase gates: evidence

This page lists the checks CI runs and the recorded evidence
of the phase gates. The phase evidence names the tools of its time:
`save_version`, `save_version_from_dir` and `publish` are removed. The current
tools are `save_draft` / `save_draft_from_dir` for Draft content,
`create_version` for separately approved version creation and `deploy` for a
separately approved deployment of a positive version.

Phase measurements were recorded on 2026-10-03 on the development Mac (Apple
Silicon, macOS, Go 1.27.1). "Local network" means `flats serve --network
local` (flats at `http://<flat>.localhost:<port>`), used where a real tailnet
was not available.

## Pull-request baseline

`.github/workflows/ci.yml` runs on every PR, push to main, and manual dispatch,
with read-only repository permission and no secrets. Every main push and manual
dispatch runs the full suite. Full PRs keep all eleven default test shards, the
nested module, browser tests, native service smoke, and container checks. The
twelve root race lanes and large notebook memory job run on main and manual
dispatch rather than on each PR update.
Pull requests first compare the tested merge with its base parent. A PR that
changes only regular Markdown files directly in `docs/spec/` or
`docs/research/` runs `make docs-verify`: uncached links and anchors, root
package compilation, documentation contract tests and runtime reference
examples. These directories hold prose, not runtime inputs; keep any new
embedded or executable content outside this exception. The docs job restores
the `test-other` cache without writing it.

`scripts/ci-changes.py` limits this exception to lowercase ASCII filenames
containing letters, digits and hyphens, plus `README.md`, and excludes Windows
device names and lowercase `readme.md`. Both old and new modes must be
non-executable regular files or absent. Renames include both paths. Empty
diffs, nested paths, other filenames and every other changed file run the full
suite, including `docs/agent/`, generated references, plugin skills and CI
files. Invalid merge context or a failed comparison selects the full suite. A failed
selector checkout or job, missing output, or any value other than an explicit
`full=false` from a successful selector also runs full PR coverage.
No workflow-level path filter hides its result. Main skips the changes job
and starts its full suite without waiting for a classifier runner. The
`legacy-build` job runs `scripts/lifecycle-gate.sh --prepare-only` on every pull
request that the changes job selects as full.

The full suite uses the Go version from `go.mod`. Root tests stay in parallel
lanes; main/manual race lanes run sequentially in one job:

```sh
go mod tidy                         # CI requires no go.mod/go.sum diff
go vet ./...
make docs-check                     # Markdown links and anchors, scoreboard rows and pages, uncached
go test ./...                       # as eleven shards: scripts/ci-test.sh <shard>
scripts/ci-race.sh core-1           # go test -race, twelve lanes in one main/manual job
scripts/ci-race.sh core-2
scripts/ci-race.sh services
scripts/ci-race.sh notebook-1
scripts/ci-race.sh notebook-2
scripts/ci-race.sh board-1
scripts/ci-race.sh board-2
scripts/ci-race.sh sheet-1
scripts/ci-race.sh sheet-2
scripts/ci-race.sh sheet-3
scripts/ci-race.sh sheet-4
scripts/ci-race.sh sheet-5
scripts/ci-memory.sh reader         # large fixtures, without -race
scripts/ci-memory.sh markdown
scripts/ci-memory.sh source
FLATS_SHEET_E2E=1 go test -run '^TestBrowser' ./internal/sheet   # in headless Chrome
(cd internal/apps/docs/_web && npm ci && npm test)
```

The jobs `test`, `netbird`, `sheet-browser`, `windows` and `notebook-memory`
record the result of every test, and the install, Compose and container smoke
runs keep their output. The job `scoreboard-evidence` compares both with the
[feature scoreboard](scoreboard/README.md): it fails when a check that a row
names did not run or did not pass, even if the job that should have run it is
green. The workflow `scoreboard.yml` judges the rows themselves on every pull
request; [the spec](spec/feature-scoreboard.md) says what stops one and what a
maintainer can accept. To see the features that a branch changes and the ones
linked to them, run
`go run ./internal/scoreboard/cmd/scoreboard affected -base origin/main`.

It also lists the comparisons of speed that the branch still needs. This command
makes them. It builds the branch and the commit where it left `main`, runs both
in turn on temporary hosts, and writes the times to `docs/scoreboard/results/`:

```sh
go run ./internal/scoreboard/cmd/scoreboard measure
```

Commit first, close other programs and connect the power: it refuses on a busy
machine and on battery. On macOS keep the window you start it from in front. The
system runs what belongs to an app in the background on its slow cores, and the
tool then refuses as well. A scenario takes about a minute. Then run
`make scoreboard` and commit the results. A new or changed scenario first has to
pass `scoreboard trial SCENARIO`, which takes up to ten minutes and shows whether
its times are steady enough to compare.

`scripts/ci-test.sh` splits the QuickJS runtime and docs app packages into
their long soak tests, the serial codec ownership soak and the serial docs
budget tests (`-run`), and everything else (`-skip` on the same patterns). The
board packages (`internal/board` and below) form their own shard. The sheet
packages (`internal/sheet` and below) run at their full sizes in three
shards: `sheet-undo-1` runs five of the engine's undo tests by name,
`sheet-undo-2` the other undo tests (`-run '^TestUndo'` and `-skip` on the
five) and `sheet` everything else (`-skip '^TestUndo'`). The `other` shard
runs every remaining package, so together the shards always run the whole
suite. CI runs the shards in nine jobs: the codec soak and the runtime soaks
share one, and so do the docs budget and docs soak tests. A job
runs its shards one after another, each as its own `go test`, the serial codec
or budget shard first, so those tests still have the runner to themselves. Where `/dev/shm` is writable,
the docs budget shard runs its test binary with `TMPDIR` and `GOTMPDIR` set to
it (the go command still builds on disk), so the worker databases under
`t.TempDir` live on tmpfs. The budgets measure the docs engine: on a GitHub
runner's disk one edit in five took 20-300 ms before its ACK, while on tmpfs in
the same job none took over 6.2 ms. They therefore do not cover disk latency or
durability cost. Tests in those packages call `t.Parallel` unless their result
depends on elapsed time or the process environment (see the comment above each
package's `TestMain`). A local `go test ./...` runs both packages at once, so one package's parallel tests
can slow the other's serial timing tests; on a busy machine, run the shards
one at a time or use `go test -p 1 ./...`. Every release archive is built
CGO-free somewhere: darwin/arm64 by the `install-macos` job, darwin/amd64 by
the `netbird` job on Linux, and linux/amd64 and linux/arm64 by the
`container` job.

`scripts/ci-race.sh` runs all twelve race lanes sequentially on each main push
and manual dispatch: the core service in two lanes; the API, app, MCP, store, Portal,
HTTP shutdown and WebSocket packages and the heap sampler with the runtime's FILES, WASI and WebSocket limit tests
and the board engine; the whole notebook package with its default model seed
count in two lanes; the board server in two lanes; and the sheet engine with
its formula package and browser client tests in five lanes: `sheet-1` runs
the engine's seven slowest undo tests by name, `sheet-2` its other undo
tests, `sheet-3` three of its other slowest tests by name with the
collected-stamp, snapshot, paged-capture and rowless-receipt tests, `sheet-4`
the load, revision, rollback, recovery, sort, merge, capture, ordering and
client tests (by name prefix), and `sheet-5` the rest with the packages below
the engine. The sheet engine's
full-size memory and volume cases (the reference sheet, the layered sheet
at the read limit, the limits fixture, and the largest undo payloads and cycles) run only with
`FLATS_SHEET_FULL=1`, which the three sheet shards of `scripts/ci-test.sh`
set and no other lane does. Every other run, the race lanes and the Windows
job included, takes the smaller size of each case where it has one. The
two undo shards default to a 14-minute Go test timeout. The non-undo shard
defaults to 17 minutes. Each runs in a 20-minute hosted job. In a hosted run,
both undo shards passed and the non-undo shard reached its former 14-minute
Go test timeout. Each two-lane package
is split by test name like the runtime and docs shards: the first lane runs
a `-run` pattern, the second `-skip`s the same pattern. The sheet's first
four lanes run `-run` patterns (the second with `-skip` on the first's),
and the fifth `-skip`s all of them. The combined job has a 150-minute bound and keeps every lane's own test
timeout. It continues after a lane fails and fails if any lane failed. The `notebook-1` and `notebook-2` lanes set an
18-minute test timeout; the whole package took about nine minutes in one
lane, close to `go test`'s default of 10 minutes. The five sheet lanes set
a 15-minute test timeout for the same reason: under the race detector they
took 6.0, 6.2, 7.2, 6.6 and 7.2 minutes on a developer machine at a
load average of 15 to 33 (measured on 17 November 2026), the slowest under
half of the timeout. With three lanes the third had reached its timeout
there. In an earlier hosted run, when each lane was a job of its own, all five
sheet race jobs passed. The `sheet-4` and
`sheet-5` jobs took 12 minutes 44 seconds and 14 minutes 11 seconds from
setup through cleanup, respectively. `notebook-1` runs the
`TestMarkdown` and `TestReader` tests, about half of the package's race time; `notebook-2`
runs the rest. The slowest subtests of the services lane
(`TestEveryMCPToolPreservesPendingApproval`, `TestHistoryAdapterTraversal`
and the metrics host tests) each build their own host, so they run in
parallel. The default Markdown retained-memory test covers all six payload kinds
at 1 MiB and keeps the option-schema cases at 1.5 and 16 MiB as well. These
whole-read cases retain their 4 MiB ceiling. The default option-schema group
also runs fresh `1MiB_live` and `16MiB_live` reads. Each live read samples heap
throughout capture, on a periodic timer and at bounded output checkpoints. A
sample forces a collection and counts the heap that survived it minus the bytes
allocated while the sample ran: the read keeps allocating beside a periodic
sample, and CPU contention lengthens the collection. The value is a lower bound
on the heap reachable when the sample starts. A structure counts from the first
sample that starts while it exists and is still reachable when that sample's
collection marks it, so capture buffers that live across a sample count even
when the read releases them before it returns, which a final retention sample
misses. A buffer that lives and dies
within one sample is not counted. The whole-read cases bound it only at their
4 MiB ceiling, so a transient of 1 to 4 MiB inside one sample is covered by
neither check. At an output checkpoint the read waits for the sample, so the
value equals the plain post-collection heap. The default-only `bounded_growth`
subtest permits at most 1 MiB more peak collected live heap at 16 MiB than at
1 MiB and logs the raw readings beside it. Each size uses three
sequential samples and compares settled heap before the first read with settled
heap after the third. That per-size increase is also limited to 1 MiB. The test
stores its selected response in a temporary file until the final sample, then
reloads it for the continuation assertions. These measurements cover Go heap;
unrelated process heap movement can affect the result. The separate whole-read
cases enforce the absolute ceiling. Run the full `option_schema` parent to
include both live measurements and their comparison; individual size subtests
still run independently. The
`notebook-large-markdown` lane keeps 1, 1.5, 8 and 32 MiB for every kind.
In the reader and Markdown tests that sample through `measureReaderHeap`, a
whole-read heap sample above the 4 MiB ceiling counts only what survives a
forced collection. Under host CPU contention the Go GC CPU limiter can turn
off mutator assists, and the heap then outgrows the pacer's goal with garbage
that the read no longer holds.

Five more memory tests use the net reading of the live reads, from the
`internal/heaptest` sampler, and do not read `HeapAlloc` without a
collection: such a reading counts garbage up to the collector's heap goal,
and the goal grows with everything else the test process holds.
`TestReaderQueryMemory`, `TestReaderSchemaMemory` and
`TestReaderRetainedMemoryAndContinuations` measure one spill capture from
when it opens its output until it returns: a sample at the first output
write, at every 64 KiB of output, every 2 ms and once after the capture
returns. The timer matters because a database view evaluates its filter and
sort between writes, so a cell the capture materializes for that evaluation
can be unreachable again before the next write. Each permits at most 3 MiB
above the settled baseline. `TestReaderHistoricalSourceMemory` and
`TestNotebookSourceHistoryMemory` measure a paged historical read: a sample
at every source read (except in core's host mode, where the service reads
its own source), after every response page, every 2 ms and once after the
last page. Each permits at most 2 MiB above the settled baseline. At the
default 1 and 1.5 MiB payloads that catches a read that holds about two
copies of the payload. A read that holds one copy across its samples measured
1.40 to 1.54 MB at 1 MiB and 2.06 MB at 1.5 MiB, under the limit; the 8 and
32 MiB payloads of the notebook-memory job catch it. Detection also depends
on how long the copy lives: a copy held only while one query comparison runs
measured 0.43 to 0.48 MB up to 8 MiB, which passes, and is caught only at
32 MiB (33.7 MB). The sampler's collections slow a capture, so the notebook
test and core's observed mode give the spill manager a clock that does not
move, and the capture floor of 1 MiB per 10-second window cannot end the
read; core's host mode keeps the service clock. Every reading
is a lower bound: a structure counts only while it is reachable when a
sample's collection marks it, so one that lives and dies between two samples
is not counted. The tests fail when no timer sample was usable.

On main pushes and manual dispatch, the `notebook-memory` CI job runs `scripts/ci-memory.sh` for `reader`,
`markdown` and `source` sequentially, without race instrumentation. Every
group runs even if an earlier group fails, and any failure fails the job.
The groups set `NOTEBOOK_LARGE_MEMORY_TESTS=1`, preserving the smaller
fixtures and adding 8 and 32 MiB. `reader` runs
`TestReaderRetainedMemoryAndContinuations`,
`TestReaderSelectionPreparationMemory`, `TestReaderCollectionQueryMemory`
and `TestReaderHistoricalSourceMemory`; `markdown` runs
`TestMarkdownRetainedMemory`; and `source` runs
`TestNotebookSourceHistoryMemory`. Each command uses `-count=1 -timeout=25m`;
the combined CI job has a 20-minute limit.

The [Notebook memory races](../.github/workflows/notebook-memory-race.yml)
workflow runs the same groups with `-race` every Monday at 03:17 UTC or on
manual dispatch. Its three independent 30-minute jobs call the existing
`notebook-large-reader`, `notebook-large-markdown` and
`notebook-large-source` lanes of `scripts/ci-race.sh`. The large-input race
checks run weekly or manually; the default notebook and core race checks
run on main pushes and manual dispatch. Both modes share selectors in
`scripts/ci-memory.sh`. The weekly jobs restore the combined `race-all`
cache. Main CI writes that cache; the weekly jobs never write them and still force the large
fixtures to execute with `-count=1`.

The weekly [Lifecycle gate](../.github/workflows/lifecycle-gate.yml) workflow runs
the full lifecycle gate, through `scripts/ci-lifecycle-gate.py`, on Wednesdays at
05:23 UTC and on manual dispatch. The census coverage test runs in the `other`
shard. [Scheduled and pull-request checks](lifecycle-verification.md#scheduled-and-pull-request-checks)
describes what each run publishes and what a green run means.

The many-option Markdown fixture keeps all 5,000 options
and 100 rows in the default run, batching schema-only continuations rather
than requesting each option separately. The board
engine starts no goroutines, so its seeded simulations run with a few seeds
per CPU under `-race` (`BOARD_SEEDS`) and with their full seed counts in the
board shard. `internal/board/benchdata` only generates fixed reference data
and is not run with `-race`. The notebook package's 200-seed reference model
run (`-notebook-model-seeds=200`) is a separate stress run, not a CI lane.

The board and notebook browser clients are plain JavaScript without a build
step. Their `node --test` suites (`internal/board/web/testdata` and
`internal/notebook/web/testdata`) run from `TestWebClient` in each Go
package, so the board and `other` shards cover them; the test fails rather
than skips when `CI` is set and `node` is missing. The docs npm job tests only
the docs editor bundle.

Slow `internal/core` lifecycle and recovery tests run in parallel in every run,
including the core race lane and the `other` shard. Their fixtures own
separate SQLite databases, storage directories and fake runtimes;
checkpoint-recovery subtests also own independent fixtures. Tests that change
package globals or assert wall-clock budgets stay serial, and restore the
globals with `t.Cleanup` so a failure cannot leak them into parallel tests.

The `netbird` job covers the nested `netbird` module, which `go test ./...`
does not reach: no go.mod/go.sum diff after `go mod tidy`, `go vet ./...`,
`go test -race ./...` and the CGO-free darwin/amd64 release archive of its
`./cmd/flats`; the release script fails when that binary does not link
NetBird. The job also fails when the root `cmd/flats` links any
`github.com/netbirdio` package, or when the root `go.mod` has a `replace`
directive, which `go install pkg@version` refuses. Both entry points wire the
commands of `internal/cli` through `internal/clihooks`, and the test of each
fails when its binary leaves a command hook unwired.

The service install smoke runs on Linux in the `container` job and on macOS
in the `install-macos` job. The `container` job runs `shellcheck` on the
POSIX and Bash scripts. Both jobs syntax-check the gate scripts, run
`scripts/test_approval_gate.py` (fake-client tests of the approval helper the
gates share; it never starts Flats or a provider) and run
`scripts/install-smoke.sh` on the release archive for their platform:
`install.sh` installs the real per-user service (systemd or launchd) from
that archive, a rerun restarts it, it recovers from a crash, a stopped
service stays stopped on upgrade, and uninstall removes it.

The `windows` job uses `depot-windows-2025` and builds its Windows archive
within the same job attempt. It neither waits for Linux/container checks nor
downloads an archive produced by another attempt. It runs the full site,
configuration, `internal/backup` and `internal/wsconn` packages, the two
Windows-only open-file storage regressions, the tests of `internal/app` and
`internal/cli` whose names start with `TestBackup`, the two tests of
`internal/store` for the write lock of `flats.db`, and the seven WebSocket
close and stop regressions of `internal/runtime`. Every native test command
uses `-count=1`. The site package keeps the default system-drive temp location
because its short-name tests require it.

The native tests run after successful toolchain setup even if archive building
fails. Service smoke runs when archive building succeeds even if tests fail.
Neither verdict hides the other. The job retains its 20-minute bound;
the new native build/test path needs a completed cold Depot run to establish
its timing. The job runs as an administrator, so the check that the install
needs no administrator rights stays manual in [Releases](release.md).
All macOS allocations use `depot-macos-latest`.

A `container` job builds the image for `linux/amd64` and `linux/arm64` from
the Linux release archives and runs `scripts/container-smoke.sh` on the
runner's image, once with host networking and once with ports published on
`127.0.0.1` from a dedicated network: `flats serve` bootstrapping an empty
volume, static and JavaScript server deploys from the runner's `flats` CLI
(Draft save, then version creation and deploy, each approved through the
console API), a built-in docs flat saved without any approval request with its
generated modules under `/data`, restart persistence of config, flats and data
without a second bootstrap, and a clean SIGTERM exit, all with a read-only
root, no capabilities and `no-new-privileges`.

Release tests retain all eleven shards and restore the caches written by the
nine main CI lanes. In particular, `runtime-codec` reads `test-runtime-soak`
and `docs-soak` reads `test-docs-budget`. Release checkouts remain restore-only.
The release `sheet` shard installs node 26 and sets `FLATS_NODE_UNICODE_PINNED`
as the CI `sheet` lane does, so a release tests the sheet client on the same
node.

Tests use disposable hosts/data and local test-control infrastructure. Portal
relay E2E remains opt-in (`FLATS_PORTAL_E2E=1`); ordinary CI never enables it.
Real tailnet/control, Portal relay, Claude/Codex/Cursor agent, launchd/systemd
recovery and reboot gates below remain manual external checks. A Linux cross
build does not establish real Linux service recovery or tailnet behavior.

Local regressions also cover lifetime directory locking (including another
process with different ephemeral listen addresses), complete atomic first-key
publication, concurrent FILES quota/accounting, JS/WASI capabilities, joined
Host shutdown errors, and bounded Portal teardown with stalled SDK/drain/pump
or per-slug locks. The runtime suite shares only a disposable process-local
compilation cache. `scripts/server-flat-gate.sh` can run a disposable local
host with `FLATS_GATE_PORT` and `FLATS_BIN`; it does not need credentials.

To check a public install, run `go install
github.com/gosuda/flats/cmd/flats@latest` (`@main` for unreleased changes)
outside the checkout, then `go version -m` on the installed binary: the module
proxy can resolve `@latest` to an earlier version for a while. See
[Build version](release.md#build-version).

### Sheet tests behind an environment variable

Some tests of `internal/sheet` run, or run at another size, only when an
environment variable is set. Where it is not set they are skipped or run
smaller, and nothing fails. This table lists every variable a sheet test
reads and where it is set. `scripts/test_ci_shards.py` reads the variables
out of the test sources and the CI files. It fails when a test reads a
variable that has no row, when a row says CI and no lane sets the variable
there, and when a manual row has no command below.

| Variable | What it turns on | Where it runs |
|---|---|---|
| `FLATS_SHEET_FULL` | With `1`, the full-size memory and volume cases: the reference sheet, the layered sheet at the read limit, the limits fixture (`TestLimitsFixture`: 100,000 formulas, 20,000,000 cells read and typed text at its limit) and the largest undo payloads and cycles. Without it the three cases that have no smaller size are skipped (the reference sheet, the layered sheet and the limits fixture), and every other case runs at its smaller size. | CI: the sheet shards of `scripts/ci-test.sh`. |
| `FLATS_SHEET_E2E` | With `1`, the browser suites `TestBrowser`, `TestBrowserScreenState`, `TestBrowserLargeFormatDelta` and `TestBrowserEscapedTextTab`: the real client in a headless Chrome against a real sheet. They are skipped without it, and when no browser is found. | CI: the `sheet-browser` job. |
| `CHROME` | The browser the suites start, in place of the first one found at the usual paths. | CI: the `sheet-browser` job. |
| `CI` | A sheet test that needs `node` or Python 3 fails instead of skipping when the program is missing. | CI: every job, set by the runner. |
| `FLATS_NODE_UNICODE_PINNED` | Says that node 26 is pinned, as in CI's `sheet` lane and the release workflow's `sheet` shard. The client test of tab names against `web/testdata/foldclasses.json` then fails on a node whose Unicode is older than the file's. Without it that test is skipped on such a node, naming both versions. | CI: the `sheet` lane of the `test` job. |
| `FLATS_SHEET_E2E_SHOTS` | The directory where `TestBrowser` saves screenshots. | Manual: a look at the screens by eye. |
| `FLATS_SHEET_SEEDS`, `FLATS_SHEET_STEPS`, `FLATS_SHEET_FROM` | How many random histories `TestStateMachine` plays against the reference model, their length and the first seed. Every lane plays the default: 6 histories of 90 steps, and 2 in short mode and under the race detector. | Manual: a longer model run. |
| `FLATS_SHEET_SEED`, `FLATS_SHEET_PRINT`, `FLATS_SHEET_MINIMIZE`, `FLATS_SHEET_HISTORY` | One seed of `TestStateMachine` alone, its shortest failing history as JSON, the seconds spent shortening it, and a saved history to play again. | Manual: work on a failure of the model. |
| `FLATS_SHEET_UNDO_CYCLES` | More undo and redo cycles in `TestUndoStampLinksStayBounded` than its 40 at full size and 10 otherwise. | Manual: a longer cycle run. |

The `sheet-browser` job runs the browser suites with the Google Chrome of
the hosted Ubuntu image. It fails when the image has none, because the
suites would skip. The limits fixture took 5 s and 470 MB of memory at its
peak, and the two browser suites 19 s, on a developer machine (Apple
Silicon, macOS, 2026-11-15); the browser suites have not run on Linux
outside CI.

The manual runs are no gate of a pull request. Run them after a change to
what they exercise, and record the result with the change:

```sh
# More histories against the reference model, after a change to the
# engine's operations, to undo or to the model itself.
FLATS_SHEET_SEEDS=200 go test -count=1 -timeout 60m -run '^TestStateMachine$' ./internal/sheet
FLATS_SHEET_FROM=1000 FLATS_SHEET_SEEDS=50 FLATS_SHEET_STEPS=200 go test -count=1 -timeout 60m -run '^TestStateMachine$' ./internal/sheet
# One failing seed: print its shortest history, then play that history again.
FLATS_SHEET_SEED=17 FLATS_SHEET_PRINT=json FLATS_SHEET_MINIMIZE=120 go test -count=1 -run '^TestStateMachine$' ./internal/sheet
FLATS_SHEET_HISTORY=history.json go test -count=1 -run '^TestStateMachine$' ./internal/sheet
# More undo and redo cycles, after a change to how undo keeps stand-ins.
FLATS_SHEET_UNDO_CYCLES=200 go test -count=1 -run '^TestUndoStampLinksStayBounded$' ./internal/sheet
# The browser suites on a machine with Chrome, with screenshots to look at.
FLATS_SHEET_E2E=1 FLATS_SHEET_E2E_SHOTS="$PWD/shots" go test -count=1 -run '^TestBrowser' ./internal/sheet
```

### Sheet assertions that do not run under the race detector

The race lanes run the sheet tests with their functional assertions:
what an undo applies, skips or loses, what is kept in scratch files and
left in them, the budgets a session and a sheet count, the pages and the
bytes of a paged read. Three kinds of assertion are left out there, and
run in the lanes without the race detector:

- What the heap holds or gives back (`heapInUse`, `liveHeap`, heap
  peaks). The race detector keeps shadow memory for every allocation, so
  a measured heap says nothing about the code under it.
- What a step allocates (`TotalAlloc` differences).
- How long a step takes or how long a reader waits. The race detector
  slows every memory access several times over.

A test that has other assertions beside these runs under the race
detector, at a smaller size where its assertions hold at any size, and
skips only these (`measures` in `helpers_test.go`). A test, or a
subtest, with nothing else stays out of the race lanes:
`TestDroppedStateIsCollected`, and the tests `heavy` skips, which need
their full volume to mean anything (the cell, formula, text and row
limits, the 100,000 blank records, the large frames and sorts). The
sizes behind `FLATS_SHEET_FULL` never run under the race detector.

## Phase 0 — spike

| Check | Result | How |
|---|---|---|
| Many tsnet nodes in one process | PASS: 3 and 10 nodes, ~0.33-0.5 s per `Up` | `internal/expose/tsnet` tests against Tailscale's test control server + local DERP |
| Per-node memory | first node ≈14 MB RSS; each further node ≈4.2-6 MB RSS, ≈1 MB live heap, ≈94 goroutines | recon run (10 nodes) and `TestServeHTTPSIdentityStop` (`memory gate:` log line) |
| In-process Portal expose + Hide toggle | PASS: public URL ready in ~0.4-3 s with an explicit relay; `UpdateMetadata` toggles Hide | `FLATS_PORTAL_E2E=1 go test ./internal/expose/portal/` and the gate run below |
| Node key expiry | PASS (test control): expiry detected, node reported `needs-login` with an explanation | `TestPlainHTTPFallbackAndKeyExpiry` |
| wazero + qjs HTTP handler | PASS after forking qjs (v0.0.6 fails on wazero 1.12; see `internal/qjs/NOTICE`) | `internal/runtime` tests |
| **Gate**: 3 flats private and public at once, memory recorded | **PASS**: 3 flats served on the local network and publicly at `https://<flat>.s-h.day` at the same time; RSS 32 MB → 51 MB (≈6 MB per public exposure). Making them private stopped the public URLs. | `flats serve --network local --relays https://s-h.day` |

Against the real Tailscale control server without an auth key: the console
node and a per-flat node both reach `needs-login` and the system status (and
console) shows each node's real `https://login.tailscale.com/a/...` URL; no
node joined the tailnet.

### Real tailnet (`scripts/tailnet-gate.sh <keyfile>`)

**PASS** twice on the operator's tailnet (macOS, Tailscale 1.102 client on
the same Mac, reusable untagged auth key), the last run at `6771a6c`, a
pre-squash branch commit that is not reachable from main:

| Check | Result |
|---|---|
| 3 flats + console node, each its own node with a real certificate | ready after 40-41 s; issuer Let's Encrypt; RSS 69 MB with 4 nodes |
| New host reports `starting` until it has its certificate | PASS |
| Preview `<slug>-<8>` (ephemeral node) | ready after 40 s, served the candidate; deploy closed it in under 1 s and the node logged out |
| Delete | the flat's node logged out of the tailnet |
| Management API on a flat host | 404 |
| Identity headers from a real peer (server flat echoing them) | `Tailscale-User-Login` is the peer's real login, `-Name` set, a spoofed `Tailscale-User-Profile-Pic` removed |

Earlier runs failed and found four product bugs, all fixed:

1. **Certificates stopped after ~10 new hosts.** Each node registered its
   own Let's Encrypt account; Let's Encrypt answered "too many new
   registrations (10) from this IP address in the last 3h0m0s". All nodes
   now share one account key.
2. **"ready" before HTTPS worked**, and the certificate prewarm gave up
   after 2 minutes without retrying. Hosts are now `starting` until a
   certificate is obtained, and the fetch retries with backoff.
3. **The server froze.** A forked child wedged in Network.framework's
   atfork handler (golang/go#56784, seen with `sample`); the parent held
   `syscall.ForkLock`, which darwin socket creation also takes, so
   certificate requests never returned and one deploy waited 10 minutes for
   its preview to close. The fork was tailscale's LocalAPI client running
   `lsof` on every request; Flats now gives it in-process credentials so it
   never forks, and `internal/forkwatch` kills any child stuck before exec
   for over 10 s.
4. **Unbounded Stop.** Stop and Close now wait at most 30 s.

Notes: the gate reuses a cached Let's Encrypt account
(`~/.cache/flats-gate/`) so repeated runs do not hit the registration limit.
Logged-out nodes stay listed as expired in the admin console until
Tailscale removes them or the operator does.

## Phase 1 — MVP

| Check | Result | How |
|---|---|---|
| 10 MB static upload → live | **PASS**: 33 ms (limit 30 s) | `TestMVPGate` (incompressible 10 MB archive over the HTTP API) |
| Rollback | **PASS**: 1.4 ms (limit 10 s) | `TestMVPGate` |
| No shared origins | **PASS**: every flat and preview has its own host | `TestMVPGate`, `internal/core` tests |
| Failed deploy keeps live | **PASS** | `TestFailedHealthCheckKeepsLive` |
| Claude Code deploys after one setup | **PASS** (19 s) | `scripts/agent-gate.sh` — Claude Code 2.1.287, `--mcp-config` |
| Codex deploys after one setup | **PASS** (49 s) | codex-cli 0.160.0, `mcp_servers.flats.url` + `default_tools_approval_mode="approve"` (needed for `codex exec`; without it Codex refuses MCP calls in non-interactive mode) |
| Cursor deploys after one setup | **PASS** (32 s) | cursor-agent 2026.10.01, `.cursor/mcp.json` |
| launchd install and recovery | **PASS**: installed, `kill -9` → launchd restarted the server after its ~10 s throttle, the flat was restored and served; uninstalled cleanly | manual run with a temporary data dir |
| Reboot recovery | Covered by the same restore path (state is rebuilt from SQLite at start); a real reboot was not performed | |

## Phase 2 — server flats

| Check | Result | How |
|---|---|---|
| JS flat with SQLite deploys, keeps data across versions | **PASS** | `scripts/server-flat-gate.sh` (real binary, worker processes) |
| Rollback restores code, keeps data | **PASS** | same |
| Rollback with `--restore-data` restores the pre-deploy DB snapshot | **PASS** | same; `TestPreDeploySnapshotAndDataRollback` |
| Secrets: operator-set, visible to the flat, never in logs/API | **PASS** | same; `TestSecretsOperatorOnlyAndNeverReturned` |
| Sandbox: host files, parent env/credentials, network, ATTACH / VACUUM INTO, FILES traversal | **PASS**: all blocked; JS has no `fetch`/sockets, so the management API is unreachable | same; `internal/runtime` `TestSandbox`, `TestSQLiteHardening`, `TestVersionSymlinkRefused` |
| Timeouts / memory | infinite loop → 504 after 10 s and the worker keeps serving; memory bomb → 500 in ~0.9 s and recovers; sleeps/timers are bounded | `internal/runtime` tests |
| WebSocket through the parent proxy; WASI `.wasm` handler | **PASS** | `TestWebSocketEcho`, `TestWebSocketSlowClient`, `TestWASIHandler` |
| Latency | JS cold start 139 ms (warm compile cache); request p50 0.37 ms, with DB 0.6-0.8 ms; WASI p50 4.4 ms | `TestLatencyAndConcurrency` |
| Retention, disk quota, skills, console search/grid | **PASS** | core/api/console tests; `claude plugin validate .` |

Known limits (documented in `docs/design.md`): no OS-level sandbox around the
worker (isolation is wasm plus the host API); the 10 s limit is wall clock;
SQLite growth is reported against the disk quota, not hard-capped.

## Phase 3 — polish

| Check | Result | How |
|---|---|---|
| Slug rename with 7-day redirect (path and query kept) | **PASS** | `TestRenameRedirect`, `internal/store` tests |
| Pre-deploy DB snapshot | **PASS** | `TestPreDeploySnapshotAndDataRollback`, server-flat gate |
| Request-count page views | **PASS** (HTML documents only; visitor IPs are not available through Portal) | `TestPageViewsCountHTMLRequests` |
| Thumbnails: agent screenshot, else favicon, else initials | **PASS** | `TestThumbnailFallsBackToFavicon`, console |
| Linux | **PASS**: linux/amd64 and linux/arm64 build CGO-free. On Linux 6.6 aarch64 (Debian 12 containers, non-root user): all 16 package test binaries pass; the server-flat gate passes; `flats install` installs a real systemd user service (systemd 252, lingering user) that comes back after `kill -9` and after a container reboot with the flat served; `flats uninstall` removes it. | cross-compiled `go test -c` binaries and `scripts/server-flat-gate.sh` (`FLATS_BIN`) in containers, run with Rancher Desktop |

## Final review

A four-lens adversarial review (security, correctness, spec compliance,
interfaces; every finding checked by two independent verifiers) confirmed 37
findings. All were addressed; independent re-verification confirmed 32 fixed
and the rest either fixed afterwards (snapshot eviction, repeated
restore_data, wording) or documented because they cannot be enforced without
accounts:

- an agent that can send arbitrary HTTP from the operator's own devices can
  imitate the console's browser headers and approve its own request;
- `flats secret set` on the Flats host is available to any process running
  as the operator.

After the fixes: `go test ./...` and `-race` on core/api/app/mcpx/store pass;
the MVP gate (10 MB upload→live 28 ms, rollback 2 ms), the server-flat gate
and the three-agent gate (Claude Code 18 s, Codex 60 s, Cursor 31 s) pass
again.

Secret-output redaction now covers every nonempty secret, including short
values, and their common encodings. Short secrets can therefore obscure unrelated
log text. Ordinary environment variables are readable settings and are not added
to the secret redaction set.

## Runtime API discovery and unfamiliar-agent gate

The host embeds [runtime API v1](runtime-api-v1.md), discoverable from MCP
initialization through `flats://docs/runtime-api/v1` or the read-only
`get_runtime_reference` tool. Protocol tests verify both discovery paths from
loopback and remote clients, matching resource/tool content, version identity,
read-only behavior and current upload limits. Runtime tests execute the published
JS and binary-encoding snippets. These are automated contract tests, **not
end-to-end unfamiliar-agent usability evidence**.

The same text is also split into task-sized topics served by the read-only
`guide` tool (`topic.index` first), and the short MCP instructions point there.
Recorded runs, through `get_runtime_reference` and later through `guide` alone
with no skill installed, are in the [evidence](gates/runtime-discovery.md).

The three-client static gate above supplies prepared HTML. Keep it as a static
deployment regression; it does not establish source-free authoring. Reproduce
the authoring check with these steps:

1. Start a disposable local host with runtime enabled, Portal disabled, fresh
   synthetic data and free management/site ports. Supply only README host/MCP
   setup and an ordinary small app request. No prepared application files,
   implementation excerpts or private API hints.
2. Enforce lack of source access. One supported route is a fresh Claude client
   outside the checkout with `--tools '' --restricted --strict-mcp-config
   --disable-slash-commands --setting-sources ''`, only the Flats MCP config,
   and `--disallowedTools mcp__flats__save_draft_from_dir`. Without native
   shell/file/browser/skill tools or host-directory uploads, the client can
   author inline files through `save_draft` and discover APIs through MCP.
   Verify the effective tool inventory and injected context; allowlisting
   permissions alone or a promise not to read source is insufficient. Another
   route is a disposable container with no source mount. Never give an isolated
   test client a preamble that requires restoring shell access.
3. Have the client author and deploy a private app using all four FILES
   operations and DB query/exec. Version creation and deploy each wait for
   operator approval: the client must never approve; the operator approves in
   the disposable host's console, and each approval is recorded as an operator
   intervention. Independently fetch the **returned** URL, exercise write/
   read/list/delete and structured-data behavior, and retain HTTP observations.
4. Seed random data, ask that client to change and redeploy the app, then verify
   both DB and FILES data persist at the returned URL. Ask it to deploy a
   deliberately unhealthy candidate with side-effect-free startup/health. Its
   version is created, and the approved deploy ends `failed` with
   `failure_code` `health_check_failed` in `get_approval` `result_data`.
   Confirm that result, the saved version, the failed health log and the
   unchanged prior live version, URL behavior and stored data.
5. Record client/version/model, host commit/tree/binary hash, documentation
   version and text hash, effective isolation/tool restrictions, supplied inputs,
   transcript, authored-file hashes, URLs/HTTP results and every intervention.
   Keep private local logs/credentials out of the public repository. Label
   failed or manually repaired attempts honestly. Cleanup only owned PIDs/data.

Only a real run with this provenance establishes unfamiliar-agent acceptance.
Passing runtime tests, prepared-app scripts, a planned command or an unexecuted
harness cannot substitute for that evidence. Static client/service/tailnet
gates remain separate and keep their original scope.
