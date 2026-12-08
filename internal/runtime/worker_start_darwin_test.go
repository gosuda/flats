package runtime

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// A descriptor below the limit moves to a close-on-exec duplicate of the
// same file at the limit or above. A descriptor at or above the limit stays.
func TestLiftDescriptorsMovesTheLowOnes(t *testing.T) {
	low, err := os.CreateTemp(t.TempDir(), "low")
	if err != nil {
		t.Fatal(err)
	}
	defer low.Close()
	high, err := os.CreateTemp(t.TempDir(), "high")
	if err != nil {
		t.Fatal(err)
	}
	defer high.Close()
	// The limit lies above the first file and at the second one.
	dup, err := unix.FcntlInt(high.Fd(), unix.F_DUPFD_CLOEXEC, int(low.Fd())+50)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dup)
	limit := dup

	fds := []int{int(low.Fd()), dup}
	moved, err := liftDescriptors(fds, limit)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, c := range moved {
			c.Close()
		}
	}()
	if len(moved) != 1 {
		t.Fatalf("%d descriptors moved, want 1", len(moved))
	}
	if fds[1] != dup {
		t.Errorf("the descriptor at the limit changed from %d to %d", dup, fds[1])
	}
	if fds[0] < limit || fds[0] == dup {
		t.Fatalf("the low descriptor moved to %d, want a new one at %d or above", fds[0], limit)
	}
	flags, err := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.FD_CLOEXEC == 0 {
		t.Error("the duplicate is not close-on-exec")
	}
	var got, want unix.Stat_t
	if err := unix.Fstat(fds[0], &got); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fstat(int(low.Fd()), &want); err != nil {
		t.Fatal(err)
	}
	if got.Ino != want.Ino || got.Dev != want.Dev {
		t.Error("the duplicate is another file")
	}
}
