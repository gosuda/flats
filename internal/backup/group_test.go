package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/sqliteuri"
	"github.com/gosuda/flats/internal/store"
)

const (
	boardRel  = "flats/x/board/board.db"
	boardRelY = "flats/y/board/board.db"
)

// twoBoards is a host whose group holds flats.db and the boards of x and y, in
// that order. The board of x is in the WAL mode, as on a running host, and that
// of y in the rollback journal mode, where a held lock stops a reader. A try that
// ends at y has started the read of x.
func twoBoards(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.board("x", "st", 4, 4)
	f.board("y", "st", 4, 4)
	f.toWAL(boardRel)
	return f
}

// groupPaths are the databases of the group of twoBoards.
func (f *fixture) groupPaths() []string {
	return []string{f.path(nameFlatsDB), f.path(boardRel), f.path(boardRelY)}
}

// toWAL puts the database rel in the WAL mode, as a host does when it opens it.
func (f *fixture) toWAL(rel string) {
	f.t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(filepath.Join(f.data, filepath.FromSlash(rel))))
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode); err != nil || mode != "wal" {
		f.t.Fatalf("%s: journal mode %q, %v; want wal", rel, mode, err)
	}
}

// fill adds about 40 KiB of rows to the database rel, so that it has more pages
// than a test copies in one step.
func (f *fixture) fill(rel string) {
	f.t.Helper()
	f.sql(rel, `CREATE TABLE filler(b BLOB)`, `INSERT INTO filler SELECT randomblob(1000) FROM (WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 40) SELECT i FROM n)`)
}

// fakeClock is the clock of the hold in a test: it moves only when the test
// moves it, so no real time decides whether a try passes the bound.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// connect opens one connection to the database at path that waits for no lock.
func connect(t *testing.T, path string) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(path)+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); db.Close() })
	return conn
}

// hold takes a lock of the database at path with begin (BEGIN IMMEDIATE or
// BEGIN EXCLUSIVE) and returns the function that lets it go.
func hold(t *testing.T, path, begin string) (release func()) {
	t.Helper()
	conn := connect(t, path)
	if _, err := conn.ExecContext(context.Background(), begin); err != nil {
		t.Fatalf("%s on %s: %v", begin, path, err)
	}
	var once sync.Once
	return func() {
		once.Do(func() { conn.ExecContext(context.Background(), `ROLLBACK`) })
	}
}

// tryWriteLock takes and releases the write lock of the database at path
// without waiting for it.
func tryWriteLock(path string) error {
	ctx := context.Background()
	db, err := sql.Open("sqlite", sqliteuri.File(path)+"?_pragma=busy_timeout(0)")
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `ROLLBACK`)
	return err
}

// inOwnProcess runs the test run of this binary in a process of its own, with
// the environment variable env set to path, and returns what it printed.
func inOwnProcess(t *testing.T, run, env, path string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+run+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), env+"="+path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s in a process of its own: %v\n%s", run, err, out)
	}
	return string(out)
}

// writeProbePath is the environment of TestWriteLockInAProcessOfItsOwn: the
// database whose write lock it tries.
const writeProbePath = "FLATS_BACKUP_WRITE_PROBE"

// TestWriteLockInAProcessOfItsOwn prints whether it can take the write lock of
// the database at writeProbePath at once. The connections of one process share
// its locks in SQLite, and the host is a process of its own, so the backup's
// test runs this in another process.
func TestWriteLockInAProcessOfItsOwn(t *testing.T) {
	path := os.Getenv(writeProbePath)
	if path == "" {
		t.Skip("runs only in a process of its own, for TestAnotherProcessCannotWriteFlatsDBWhileTheGroupStarts")
	}
	switch err := tryWriteLock(path); {
	case err == nil:
		t.Log("write probe: free")
	case isBusy(err):
		t.Log("write probe: busy")
	default:
		t.Fatal(err)
	}
}

// writeLockBusy reports whether another process than this test's finds the
// write lock of the database at path taken.
func writeLockBusy(t *testing.T, path string) bool {
	t.Helper()
	out := inOwnProcess(t, "TestWriteLockInAProcessOfItsOwn", writeProbePath, path)
	switch {
	case strings.Contains(out, "write probe: busy"):
		return true
	case strings.Contains(out, "write probe: free"):
		return false
	}
	t.Fatalf("the write probe printed no answer:\n%s", out)
	return false
}

// released fails the test when the backup still holds a lock or a read
// transaction on one of the databases at paths. On a database in the WAL mode a
// write commits at once, and a TRUNCATE checkpoint after it is not busy, which it
// is while a read transaction holds an older snapshot. On a database in the
// rollback journal mode an exclusive lock is taken at once, which it is not
// while a read transaction holds a shared lock.
func released(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := releasedOne(p); err != nil {
			t.Errorf("%s is not released: %v", p, err)
		}
	}
}

func releasedOne(path string) error {
	ctx := context.Background()
	db, err := sql.Open("sqlite", sqliteuri.File(path)+"?_pragma=busy_timeout(0)")
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var mode string
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
			return fmt.Errorf("an exclusive lock: %w", err)
		}
		_, err := conn.ExecContext(ctx, `ROLLBACK`)
		return err
	}
	for _, s := range []string{`CREATE TABLE IF NOT EXISTS release_check(a)`, `INSERT INTO release_check VALUES(1)`} {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("a write: %w", err)
		}
	}
	var busy, log, done int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("a TRUNCATE checkpoint is busy: a read transaction is still open")
	}
	return nil
}

func (f *fixture) path(rel string) string { return filepath.Join(f.data, filepath.FromSlash(rel)) }

// The read transactions of the group start while flats.db is write-locked, each
// once, and the copy holds the state of that moment: an entry that the host
// creates, imports and acknowledges once the lock is released is in neither copy
// (rule 15).
func TestTheGroupStartsItsSnapshotsUnderTheWriteLockOfFlatsDB(t *testing.T) {
	t.Parallel()
	for _, tc := range outboxCases {
		t.Run(tc.typ, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tc.add(f, "x", 4, 4)
			f.toWAL(tc.rel)
			flats := f.path(nameFlatsDB)
			o := f.options("c1")
			pins := map[string]int{}
			o.group.afterPin = func(rel string) {
				pins[rel]++
				if err := tryWriteLock(flats); err == nil || !isBusy(err) {
					t.Errorf("a write lock of flats.db when the read of %s started: %v, want busy", rel, err)
				}
			}
			o.group.afterRelease = func() { tc.bump(f, 5) } // these writes commit: the lock is free
			res, err := f.run(o)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string]int{nameFlatsDB: 1, tc.rel: 1}; !maps.Equal(pins, want) {
				t.Errorf("read transactions started %v, want %v", pins, want)
			}
			if res.Attempts != 1 {
				t.Errorf("attempts = %d, want 1", res.Attempts)
			}
			cursors, err := readCursors(context.Background(), filepath.Join(res.Out, "data", nameFlatsDB))
			if err != nil || len(cursors) != 1 || cursors[0].seq != 4 {
				t.Errorf("the cursors of the copy are %+v, %v; want x at 4, the state of the hold", cursors, err)
			}
			st, err := readOutbox(context.Background(), filepath.Join(res.Out, "data", filepath.FromSlash(tc.rel)), tc.typ)
			if err != nil || st.last != 4 {
				t.Errorf("the outbox of the copy reaches %d, %v; want 4, the state of the hold", st.last, err)
			}
		})
	}
}

// Another process, as the host is, finds the write lock of flats.db taken while
// the read transactions of the group start, and free once they have started
// (rule 15).
func TestAnotherProcessCannotWriteFlatsDBWhileTheGroupStarts(t *testing.T) {
	t.Parallel()
	f := twoBoards(t)
	f.toWAL(nameFlatsDB)
	flats := f.path(nameFlatsDB)
	o := f.options("c1")
	busy := map[string]bool{}
	o.group.afterLock = func() { busy["after the lock"] = writeLockBusy(t, flats) }
	o.group.afterPin = func(rel string) { busy["after the read of "+rel] = writeLockBusy(t, flats) }
	o.group.afterRelease = func() { busy["after the release"] = writeLockBusy(t, flats) }
	if _, err := f.run(o); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"after the lock":                   true,
		"after the read of " + nameFlatsDB: true,
		"after the read of " + boardRel:    true,
		"after the read of " + boardRelY:   true,
		"after the release":                false,
	}
	if !maps.Equal(busy, want) {
		t.Errorf("another process found the write lock of flats.db taken %v, want %v", busy, want)
	}
}

// A try that ends releases the lock and ends every read transaction before the
// next try, which then pins the group (rule 15). In the first two cases the try
// ends after the read of the board of x started.
func TestATryThatEndsReleasesTheGroupBeforeTheNext(t *testing.T) {
	t.Parallel()
	t.Run("the bound passes", func(t *testing.T) {
		t.Parallel()
		f := twoBoards(t)
		o := f.options("c1")
		clock := &fakeClock{}
		o.group.now = clock.now
		tries, ended, pinnedX := 0, 0, 0
		o.group.afterLock = func() { tries++ }
		o.group.afterPin = func(rel string) {
			if rel == boardRel {
				if pinnedX++; tries == 1 {
					clock.advance(maxHold)
				}
			}
		}
		o.group.afterEnd = func() {
			if ended++; pinnedX != 1 {
				t.Errorf("the try ended with %d reads of the board of x started, want 1", pinnedX)
			}
			released(t, f.groupPaths()...)
		}
		res, err := f.run(o)
		if err != nil {
			t.Fatal(err)
		}
		if tries != 2 || ended != 1 || res.Retries != 1 || res.Attempts != 1 {
			t.Errorf("tries = %d, ended = %d, retries = %d, attempts = %d; want 2, 1, 1 and 1", tries, ended, res.Retries, res.Attempts)
		}
	})
	t.Run("a member is busy", func(t *testing.T) {
		t.Parallel()
		f := twoBoards(t)
		o := f.options("c1")
		var let func()
		tries, ended, pinnedX := 0, 0, 0
		o.group.afterLock = func() {
			if tries++; tries == 1 {
				let = hold(t, f.path(boardRelY), `BEGIN EXCLUSIVE`)
			}
		}
		o.group.afterPin = func(rel string) {
			if rel == boardRel {
				pinnedX++
			}
		}
		o.group.afterEnd = func() {
			if ended++; pinnedX != 1 {
				t.Errorf("the try ended with %d reads of the board of x started, want 1", pinnedX)
			}
			let()
			released(t, f.groupPaths()...)
		}
		res, err := f.run(o)
		if err != nil {
			t.Fatal(err)
		}
		if tries != 2 || ended != 1 || res.Retries != 1 {
			t.Errorf("tries = %d, ended = %d, retries = %d; want 2, 1 and 1", tries, ended, res.Retries)
		}
	})
	t.Run("an attempt at coherence fails", func(t *testing.T) {
		t.Parallel()
		tc := outboxCases[0]
		f, o := outsideTheGroup(t, tc)
		attempts, checked, bumped := 0, 0, false
		o.group.afterRelease = func() { attempts++ }
		o.afterSnapshot = func(rel string) {
			switch {
			case rel == tc.rel && !bumped:
				bumped = true
				tc.bump(f, 5)
			case rel == tc.relOf("a") && attempts == 1: // the last snapshot of the group, before the check
				checked++
				released(t, f.path(nameFlatsDB), f.path(rel))
			}
		}
		res, err := f.run(o)
		if err != nil || res.Attempts != 2 {
			t.Fatalf("Run = %+v, %v; want two attempts", res, err)
		}
		if checked != 1 {
			t.Errorf("the group of the first attempt was checked %d times, want once", checked)
		}
	})
}

// An interrupt while the group starts, after the read of the board of x started,
// and one during the copy of a member that still has pages to copy, end every
// read transaction and leave neither PATH nor the partial directory (rules 15
// and 23).
func TestAnInterruptReleasesTheGroupAndLeavesNothing(t *testing.T) {
	t.Parallel()
	t.Run("while the group starts", func(t *testing.T) {
		t.Parallel()
		f := twoBoards(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		o := f.options("c1")
		ended := 0
		o.group.afterPin = func(rel string) {
			if rel == boardRel {
				cancel()
			}
		}
		o.group.afterEnd = func() {
			ended++
			released(t, f.groupPaths()...)
		}
		_, err := Run(ctx, o)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want the interrupt", err)
		}
		if ended != 1 {
			t.Errorf("the try ended %d times, want once", ended)
		}
		released(t, f.groupPaths()...)
		f.nothingLeft()
	})
	t.Run("during the copy", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.board("x", "st", 4, 4)
		f.fill(boardRel)
		f.toWAL(boardRel)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		o := f.options("c1")
		var mu sync.Mutex
		sawPagesLeft := false
		o.group.pagesPerStep = 1
		o.group.inCopy = func(_ string, remaining int) {
			mu.Lock()
			defer mu.Unlock()
			if remaining > 0 && !sawPagesLeft {
				sawPagesLeft = true
				cancel()
			}
		}
		_, err := Run(ctx, o)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want the interrupt", err)
		}
		if !sawPagesLeft {
			t.Fatal("no copy had pages left when the interrupt came")
		}
		released(t, f.path(nameFlatsDB), f.path(boardRel))
		f.nothingLeft()
	})
}

// Three tries that end on the same cause fail the backup with the error of
// that cause and the rerun advice, with the group released (rule 15).
func TestThreeEndedTriesFailTheBackup(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set   func(t *testing.T, f *fixture, o *Options) (release func())
		want  string
		locks int // the tries that took the lock
	}{
		"the bound passes": {
			set: func(t *testing.T, f *fixture, o *Options) func() {
				clock := &fakeClock{}
				o.group.now = clock.now
				o.group.afterPin = func(string) { clock.advance(maxHold) }
				return func() {}
			},
			want: "snapshot flats.db: the snapshots of flats.db and its outbox databases did not start within one second of taking its write lock", locks: 3,
		},
		"a member stays busy": {
			set: func(t *testing.T, f *fixture, o *Options) func() {
				var let func()
				o.group.afterLock = func() {
					if let == nil {
						let = hold(t, f.path(boardRel), `BEGIN EXCLUSIVE`)
					}
				}
				return func() {
					if let != nil {
						let()
					}
				}
			},
			want: "snapshot " + boardRel + ": database is locked", locks: 1, // tries 2 and 3 end in the read before them
		},
		"the write lock stays taken": {
			set: func(t *testing.T, f *fixture, o *Options) func() {
				return hold(t, f.path(nameFlatsDB), `BEGIN IMMEDIATE`)
			},
			want: "snapshot flats.db: the write lock of flats.db: database is locked", locks: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.board("x", "st", 4, 4)
			o := f.options("c1")
			o.busyTimeout = 50 * time.Millisecond
			release := tc.set(t, f, &o)
			locks := 0
			lockHook := o.group.afterLock
			o.group.afterLock = func() {
				locks++
				if lockHook != nil {
					lockHook()
				}
			}
			_, err := f.run(o)
			release()
			var rerun *RerunError
			if !errors.As(err, &rerun) || !strings.HasPrefix(err.Error(), tc.want) || !strings.HasSuffix(err.Error(), "; run the backup again") {
				t.Fatalf("err = %v, want %q and the rerun advice", err, tc.want)
			}
			if locks != tc.locks {
				t.Errorf("the lock was taken %d times, want %d", locks, tc.locks)
			}
			released(t, f.path(nameFlatsDB), f.path(boardRel))
			f.nothingLeft()
		})
	}
}

// A write lock of flats.db that another connection lets go after the first try
// does not fail the backup.
func TestTheGroupTakesTheWriteLockOnALaterTry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.board("x", "st", 4, 4)
	o := f.options("c1")
	o.busyTimeout = 50 * time.Millisecond
	let := hold(t, f.path(nameFlatsDB), `BEGIN IMMEDIATE`)
	o.group.afterEnd = let
	res, err := f.run(o)
	if err != nil || res.Retries != 1 {
		t.Fatalf("Run = %+v, %v; want one retry", res, err)
	}
}

// The tries of one attempt hold the lock for at most maxTries times maxHold, and
// a write of the host that waits through all of them must not reach its own busy
// timeout (rule 15).
func TestTheHoldsOfOneAttemptStayBelowTheBusyTimeoutOfTheHost(t *testing.T) {
	t.Parallel()
	if total := time.Duration(maxTries)*maxHold + time.Second; total > store.BusyTimeout {
		t.Fatalf("%d tries of %v and a second of slack are %v, above the host's busy timeout %v", maxTries, maxHold, total, store.BusyTimeout)
	}
}

// The bound of rule 15 is one second, and a try does not end before it: a try
// whose clock shows a nanosecond less than the bound at the start of every read
// transaction pins the group without another try.
func TestATryJustShortOfTheBoundDoesNotEnd(t *testing.T) {
	t.Parallel()
	if maxHold != time.Second {
		t.Fatalf("maxHold = %v, want the one second of rule 15", maxHold)
	}
	f := twoBoards(t)
	o := f.options("c1")
	clock := &fakeClock{}
	o.group.now = clock.now
	locks := 0
	o.group.afterLock = func() {
		locks++
		clock.advance(maxHold - time.Nanosecond)
	}
	res, err := f.run(o)
	if err != nil {
		t.Fatal(err)
	}
	if locks != 1 || res.Retries != 0 {
		t.Errorf("locks = %d, retries = %d; want 1 and 0", locks, res.Retries)
	}
}

// The time between taking the lock and the first read transaction counts toward
// the bound: a try that reaches the bound in it ends before it starts a read,
// and the next try pins the group (rule 15).
func TestATryThatReachesTheBoundBeforeItsFirstReadEnds(t *testing.T) {
	t.Parallel()
	f := twoBoards(t)
	o := f.options("c1")
	clock := &fakeClock{}
	o.group.now = clock.now
	locks, pins := 0, map[int]int{} // pins counts the reads started in each try
	o.group.afterLock = func() {
		if locks++; locks == 1 {
			clock.advance(maxHold)
		}
	}
	o.group.afterPin = func(string) { pins[locks]++ }
	res, err := f.run(o)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[int]int{2: 3}; locks != 2 || res.Retries != 1 || !maps.Equal(pins, want) {
		t.Errorf("locks = %d, retries = %d, reads started in each try %v; want 2, 1 and %v", locks, res.Retries, pins, want)
	}
}

// The hold is timed from the moment the write lock of flats.db is taken, so a
// wait for the lock does not count toward the bound: the command reads the clock
// of the hold only while it holds the lock (rule 15).
func TestTheHoldIsTimedFromTheWriteLock(t *testing.T) {
	t.Parallel()
	f := twoBoards(t)
	flats := f.path(nameFlatsDB)
	o := f.options("c1")
	reads := 0
	o.group.now = func() time.Time {
		reads++
		if err := tryWriteLock(flats); err == nil || !isBusy(err) {
			t.Errorf("a write lock of flats.db when the clock of the hold was read: %v, want busy", err)
		}
		return time.Time{}
	}
	if _, err := f.run(o); err != nil {
		t.Fatal(err)
	}
	if reads == 0 {
		t.Error("the clock of the hold was not read")
	}
}

// With no outbox database in the group there is nothing to pair with flats.db,
// and the command takes no lock (rule 15).
func TestAGroupOfFlatsDBAloneTakesNoLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.server("s")
	o := f.options("c1")
	locked := false
	o.group.afterLock = func() { locked = true }
	if _, err := f.run(o); err != nil {
		t.Fatal(err)
	}
	if locked {
		t.Error("a group of flats.db alone took the write lock")
	}
}

// Every snapshot of the group is a VACUUM INTO of its pinned copy: in the
// rollback journal mode, with no row that was deleted before the backup, and
// with no temporary file left in the copy (rule 4).
func TestTheSnapshotsOfTheGroupAreCompactedAndLeaveNoTemporaryFile(t *testing.T) {
	t.Parallel()
	for _, tc := range outboxCases {
		t.Run(tc.typ, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tc.add(f, "x", 4, 4)
			f.toWAL(tc.rel)
			marker := "deleted-row-" + tc.typ
			for _, rel := range []string{nameFlatsDB, tc.rel} {
				f.sql(rel, `CREATE TABLE scratch(t TEXT)`, `INSERT INTO scratch VALUES('`+marker+`')`, `DELETE FROM scratch`)
				if b, err := os.ReadFile(f.path(rel)); err != nil || !bytes.Contains(b, []byte(marker)) {
					t.Fatalf("%s does not hold the deleted row for the test: %v", rel, err)
				}
			}
			o := f.options("c1")
			var mu sync.Mutex
			modes := map[string]fs.FileMode{}
			o.group.inCopy = func(rel string, _ int) {
				mu.Lock()
				defer mu.Unlock()
				if _, ok := modes[rel]; ok {
					return
				}
				tmp, err := filepath.Glob(filepath.Join(o.Out+".partial-*", "data", filepath.FromSlash(rel)+pinnedSuffix))
				if err != nil || len(tmp) != 1 {
					t.Errorf("the temporary file of %s: %v, %v; want one", rel, tmp, err)
					return
				}
				if st, err := os.Stat(tmp[0]); err != nil {
					t.Error(err)
				} else {
					modes[rel] = st.Mode().Perm()
				}
			}
			res, err := f.run(o)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" {
				if want := map[string]fs.FileMode{nameFlatsDB: 0o600, tc.rel: 0o600}; !maps.Equal(modes, want) {
					t.Errorf("the temporary files had the modes %v, want %v (rule 10)", modes, want)
				}
			}
			for _, rel := range []string{nameFlatsDB, tc.rel} {
				b, err := os.ReadFile(filepath.Join(res.Out, "data", filepath.FromSlash(rel)))
				if err != nil {
					t.Fatal(err)
				}
				if len(b) < 20 || b[18] != 1 || b[19] != 1 {
					t.Errorf("%s: the header gives the versions %v, want 1 and 1 (rollback journal)", rel, b[18:20])
				}
				if bytes.Contains(b, []byte(marker)) {
					t.Errorf("%s: the snapshot holds a row deleted before the backup", rel)
				}
			}
			filepath.WalkDir(res.Out, func(p string, d fs.DirEntry, err error) error {
				if err == nil && strings.HasSuffix(p, pinnedSuffix) {
					t.Errorf("%s is left in the copy", p)
				}
				return nil
			})
			if got, err := Verify(context.Background(), res.Out); err != nil || len(got.Failures) > 0 {
				t.Errorf("Verify = %+v, %v", got, err)
			}
		})
	}
}

// A member is copied in steps of pages from its read transaction, and an entry
// that the host adds to its outbox between two steps is not in the copy, which
// holds the state of the read transaction and passes the checks of --verify
// (rule 15, step 5).
func TestAWriteBetweenTwoStepsOfTheCopyIsNotInTheCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range outboxCases {
		t.Run(tc.typ, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tc.add(f, "x", 4, 4)
			f.fill(tc.rel)
			f.toWAL(tc.rel)
			o := f.options("c1")
			o.group.pagesPerStep = 1
			var mu sync.Mutex
			steps, wrote := 0, false
			var writeErr error
			o.group.inCopy = func(rel string, remaining int) {
				mu.Lock()
				defer mu.Unlock()
				if rel != tc.rel {
					return
				}
				if steps++; remaining > 0 && !wrote {
					wrote = true
					writeErr = execOn(f.path(tc.rel), tc.entry) // not f.sql: the hook runs in the goroutine of the copy, where t.Fatal must not
				}
			}
			res, err := f.run(o)
			if err != nil {
				t.Fatal(err)
			}
			if !wrote || writeErr != nil || steps < 2 {
				t.Fatalf("the copy of %s took %d steps, and the write between two of them: %v, %v; want a write between two steps", tc.rel, steps, wrote, writeErr)
			}
			ctx := context.Background()
			if last, err := liveSequence(f.path(tc.rel), tc.table); err != nil || last != 5 {
				t.Fatalf("the live outbox reaches %d, %v; want 5", last, err)
			}
			if copied, err := readOutbox(ctx, filepath.Join(res.Out, "data", filepath.FromSlash(tc.rel)), tc.typ); err != nil || copied.last != 4 {
				t.Errorf("the outbox of the copy reaches %d, %v; want 4, the state of the read transaction", copied.last, err)
			}
			if got, err := Verify(ctx, res.Out); err != nil || len(got.Failures) > 0 {
				t.Errorf("Verify = %+v, %v", got, err)
			}
		})
	}
}

// liveSequence reads the last sequence number of table in the database at path,
// with its -wal file, which readOutbox leaves out.
func liveSequence(path, table string) (int64, error) {
	db, err := sql.Open("sqlite", sqliteuri.File(path))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var last int64
	err = db.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = ?`, table).Scan(&last)
	return last, err
}

// execOn runs statements against the database at path on a connection of its
// own and returns the first error.
func execOn(path string, stmts ...string) error {
	db, err := sql.Open("sqlite", sqliteuri.File(path))
	if err != nil {
		return err
	}
	defer db.Close()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// The command needs write permission on flats.db for the lock of rule 15. The
// preflight refuses without it, before anything is written (rule 12), and the
// group fails when the permission goes during the copy.
func TestTheBackupNeedsWritePermissionOnFlatsDB(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs the Unix mode bits to deny a write, which the superuser ignores")
	}
	readOnly := func(t *testing.T, f *fixture) {
		p := f.path(nameFlatsDB)
		if err := os.Chmod(p, 0o400); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(p, 0o600) })
	}
	t.Run("before the backup", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.board("x", "st", 4, 4)
		readOnly(t, f)
		_, err := f.run(f.options("c1"))
		var refused *RefusedError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "write permission on flats.db") {
			t.Fatalf("err = %v, want a refusal that names the write permission on flats.db", err)
		}
		f.nothingLeft()
	})
	t.Run("during the copy", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.board("x", "st", 4, 4)
		o := f.options("c1")
		o.afterStep = func(step int) error {
			if step == 14 {
				readOnly(t, f)
			}
			return nil
		}
		locked := false
		o.group.afterLock = func() { locked = true }
		_, err := f.run(o)
		var refused *RefusedError
		if err == nil || errors.As(err, &refused) || !strings.Contains(err.Error(), "snapshot flats.db") {
			t.Fatalf("err = %v, want a failure of the snapshot of flats.db that is no refusal", err)
		}
		if locked {
			t.Error("the group took a lock that holds nothing")
		}
		f.nothingLeft()
	})
}

// A flats.db that is gone when the group checks that it may write it is looked
// for three times, as any database of the group, and the backup fails with the
// rerun advice (rules 8 and 15).
func TestAFlatsDBThatIsGoneAtTheGroupFailsWithTheRerunAdvice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.server("s")
	f.board("x", "st", 4, 4)
	o := f.options("c1")
	o.afterSnapshot = func(rel string) {
		if strings.HasPrefix(rel, "flats/s/") { // outside the group, after the cursors were read
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(f.path(nameFlatsDB) + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Error(err)
				}
			}
		}
	}
	_, err := f.run(o)
	var rerun *RerunError
	if !errors.As(err, &rerun) || !strings.HasPrefix(err.Error(), "flats.db is gone") {
		t.Fatalf("err = %v, want flats.db to be gone with the rerun advice", err)
	}
	f.nothingLeft()
}

// The lock connection of the group closes while a read-only connection to
// flats.db is open, so the backup of a stopped host does not checkpoint it:
// flats.db keeps its bytes, and the -wal file keeps its bytes or appears empty,
// whether the backup succeeds, ends its first try on the bound, or is
// interrupted (rule 11).
func TestTheGroupLeavesFlatsDBOfAStoppedHostAsItWas(t *testing.T) {
	t.Parallel()
	for _, crashed := range []bool{false, true} {
		for _, end := range []string{"success", "a try passes the bound", "an interrupt"} {
			t.Run(fmt.Sprintf("crashed %v/%s", crashed, end), func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				f.board("x", "st", 4, 4)
				data := f.data
				if crashed {
					data = stoppedHostWithAWalFile(t, f, boardRel)
				}
				live, wal := filepath.Join(data, nameFlatsDB), filepath.Join(data, nameFlatsDB+"-wal")
				before, err := os.ReadFile(live)
				if err != nil {
					t.Fatal(err)
				}
				walBefore, walErr := os.ReadFile(wal)
				if crashed != (walErr == nil) {
					t.Fatalf("the -wal file before the backup: %v, want one only for the crashed host", walErr)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				o := f.options("c1")
				o.DataDir, o.ConfigPath = data, ""
				switch end {
				case "a try passes the bound":
					clock := &fakeClock{}
					o.group.now = clock.now
					first := true
					o.group.afterPin = func(string) {
						if first {
							first = false
							clock.advance(maxHold)
						}
					}
				case "an interrupt":
					o.group.afterPin = func(string) { cancel() }
				}
				res, err := Run(ctx, o)
				switch {
				case end == "an interrupt":
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("err = %v, want the interrupt", err)
					}
				case err != nil:
					t.Fatal(err)
				case end == "a try passes the bound" && res.Retries != 1:
					t.Fatalf("retries = %d, want 1: the first try did not end on the bound", res.Retries)
				}
				if after, err := os.ReadFile(live); err != nil || !bytes.Equal(before, after) {
					t.Errorf("flats.db changed: %d bytes before, %d after, %v", len(before), len(after), err)
				}
				walAfter, err := os.ReadFile(wal)
				switch {
				case crashed && (err != nil || !bytes.Equal(walBefore, walAfter)):
					t.Errorf("the -wal file changed: %d bytes before, %d after, %v", len(walBefore), len(walAfter), err)
				case !crashed && err == nil && len(walAfter) != 0:
					t.Errorf("a -wal file of %d bytes appeared, want none or an empty one", len(walAfter))
				}
			})
		}
	}
}
