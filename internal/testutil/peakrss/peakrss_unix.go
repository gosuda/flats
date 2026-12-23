//go:build unix

// Package peakrss measures the peak resident memory of test subprocesses.
package peakrss

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const (
	vmHWMPrefix = "VmHWM:"
	vmRSSPrefix = "VmRSS:"
	markPrefix  = "peakrss mark:"
)

// Report prints the high-water mark of the child's address space on Linux,
// where rusage can retain a peak from before exec.
func Report(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
	fmt.Println(statusLine(t, vmHWMPrefix))
}

// Mark starts the part of the child that Growth measures. It gives the
// memory that the Go heap holds unused back to the system, so that none of
// it is given back while the part runs, and prints the resident memory that
// the part starts with. A later Mark starts the part again.
func Mark(t *testing.T) {
	t.Helper()
	debug.FreeOSMemory()
	var kib int64
	if runtime.GOOS == "linux" {
		kib = sizeKiB(t, statusLine(t, vmRSSPrefix), vmRSSPrefix)
	} else {
		out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		if err != nil {
			t.Fatalf("ps: %v", err)
		}
		kib, err = strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		if err != nil || kib <= 0 || kib > math.MaxInt64/1024 {
			t.Fatalf("invalid resident memory %q from ps", out)
		}
	}
	fmt.Println(markPrefix, kib*1024)
}

// Bytes returns the child's peak resident memory in bytes.
func Bytes(t *testing.T, state *os.ProcessState, output []byte) int64 {
	t.Helper()
	if runtime.GOOS != "linux" {
		peak := int64(state.SysUsage().(*syscall.Rusage).Maxrss)
		if runtime.GOOS != "darwin" {
			peak *= 1024 // kilobytes elsewhere
		}
		return peak
	}
	var peak int64
	for line := range strings.SplitSeq(string(output), "\n") {
		if !strings.HasPrefix(line, vmHWMPrefix) {
			continue
		}
		if peak != 0 {
			t.Fatalf("repeated VmHWM report %q", line)
		}
		peak = sizeKiB(t, line, vmHWMPrefix) * 1024
	}
	if peak == 0 {
		t.Fatal("the child did not report VmHWM")
	}
	return peak
}

// Growth returns how far the child's peak resident memory is above the
// memory that the part its last Mark started began with, in bytes. What the
// part holds at one moment counts in full; a peak from before the mark can
// add to it.
func Growth(t *testing.T, state *os.ProcessState, output []byte) int64 {
	t.Helper()
	var start int64
	for line := range strings.SplitSeq(string(output), "\n") {
		value, ok := strings.CutPrefix(line, markPrefix+" ")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n <= 0 {
			t.Fatalf("invalid mark %q", line)
		}
		start = n
	}
	if start == 0 {
		t.Fatal("the child did not mark the part to measure")
	}
	return Bytes(t, state, output) - start
}

// statusLine returns the line of /proc/self/status that begins with prefix.
func statusLine(t *testing.T, prefix string) string {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("%s is missing from /proc/self/status", strings.TrimSuffix(prefix, ":"))
	return ""
}

// sizeKiB returns the size in kilobytes of a line of /proc/self/status.
func sizeKiB(t *testing.T, line, prefix string) int64 {
	t.Helper()
	fields := strings.Fields(strings.TrimPrefix(line, prefix))
	if len(fields) != 2 || fields[1] != "kB" {
		t.Fatalf("invalid %s report %q", strings.TrimSuffix(prefix, ":"), line)
	}
	n, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || n == 0 || n > math.MaxInt64/1024 {
		t.Fatalf("invalid %s size %q", strings.TrimSuffix(prefix, ":"), fields[0])
	}
	return int64(n)
}
