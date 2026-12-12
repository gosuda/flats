//go:build darwin || linux

package backup

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// The bytes of a database file on which SQLite's unix VFS takes its shared lock
// with fcntl: SHARED_FIRST and SHARED_SIZE of os_unix.c.
const (
	sqliteSharedFirst = 0x40000000 + 2
	sqliteSharedSize  = 510
)

// lockProbePath is the environment of TestReadLockInAProcessOfItsOwn: the file
// whose shared bytes it tests.
const lockProbePath = "FLATS_BACKUP_LOCK_PROBE"

// TestReadLockInAProcessOfItsOwn prints whether another process holds a lock on
// the shared bytes of the file at lockProbePath. A process cannot see its own
// fcntl locks, so the backup's test runs this in a process of its own.
func TestReadLockInAProcessOfItsOwn(t *testing.T) {
	path := os.Getenv(lockProbePath)
	if path == "" {
		t.Skip("runs only in a process of its own, for TestTheReaderOfFlatsDBKeepsItsReadLock")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart, Start: sqliteSharedFirst, Len: sqliteSharedSize}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		t.Fatal(err)
	}
	if lk.Type == syscall.F_UNLCK {
		t.Log("lock probe: unlocked")
	} else {
		t.Log("lock probe: locked")
	}
}

// readLockHeld reports whether a process other than the probe's, such as this
// test's, holds the shared lock of the database at path.
func readLockHeld(t *testing.T, path string) bool {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestReadLockInAProcessOfItsOwn$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), lockProbePath+"="+path)
	out, err := cmd.CombinedOutput()
	switch {
	case err != nil:
		t.Fatalf("the lock probe's process: %v\n%s", err, out)
	case strings.Contains(string(out), "lock probe: locked"):
		return true
	case strings.Contains(string(out), "lock probe: unlocked"):
		return false
	}
	t.Fatalf("the lock probe printed no answer:\n%s", out)
	return false
}

// The read-only connection of step 1 to flats.db keeps its fcntl read lock
// while the group starts and after the lock connection closes: no check of the
// command closes a descriptor of flats.db while a connection to it is open,
// which would drop every lock of the process on the file (rules 11 and 15). In
// the WAL mode a connection holds that lock from its first read to its close,
// and the lock connection of step 2 adds none that another process can see.
func TestTheReaderOfFlatsDBKeepsItsReadLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.board("x", "st", 4, 4)
	f.toWAL(nameFlatsDB)
	flats := f.path(nameFlatsDB)
	o := f.options("c1")
	held := map[string]bool{}
	o.group.afterLock = func() { held["after the lock"] = readLockHeld(t, flats) }
	o.group.afterRelease = func() { held["after the release"] = readLockHeld(t, flats) }
	if _, err := f.run(o); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"after the lock", "after the release"} {
		if seen, ok := held[when]; !ok || !seen {
			t.Errorf("%s, another process saw the read lock of flats.db: %v (probed: %v); want it held", when, seen, ok)
		}
	}
	if readLockHeld(t, flats) {
		t.Error("the read lock of flats.db is still held after the backup")
	}
}
