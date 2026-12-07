//go:build !windows

package runtime

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	goruntime "runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	testStartProbeEnv = "FLATS_TEST_START_PROBE"
	// testStrayFD is far above the descriptors that the Go runtime of the
	// probe opens for itself.
	testStrayFD = 200
)

// startProbeReport is what the probe process writes to standard error.
type startProbeReport struct {
	Args       []string
	Env        []string
	Dir        string
	Stdin      string
	StdoutNull bool
	StrayOpen  bool
}

// The probe runs in place of the tests when startWorker starts this binary
// with testStartProbeEnv: it reports what it was given and exits with 7.
func init() {
	if os.Getenv(testStartProbeEnv) != "1" {
		return
	}
	r := startProbeReport{Args: os.Args, Env: os.Environ()}
	r.Dir, _ = os.Getwd()
	in, _ := io.ReadAll(os.Stdin)
	r.Stdin = string(in)
	if out, err := os.Stdout.Stat(); err == nil {
		if null, err := os.Stat(os.DevNull); err == nil {
			r.StdoutNull = os.SameFile(out, null)
		}
	}
	_, err := unix.FcntlInt(testStrayFD, unix.F_GETFD, 0)
	r.StrayOpen = err == nil
	json.NewEncoder(os.Stderr).Encode(r)
	os.NewFile(3, "fd3").WriteString("from fd 3")
	os.Exit(7)
}

// readAll reads r to its end. The deadline only stops a run in which a
// write end of the pipe leaked: such a run fails here and does not hang.
func readAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	if d, ok := r.(interface{ SetReadDeadline(time.Time) error }); ok {
		d.SetReadDeadline(time.Now().Add(2 * time.Minute))
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func startProbeCmd(t *testing.T) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "probe-argument")
	cmd.Env = []string{testStartProbeEnv + "=1"}
	cmd.Dir = "/"
	return cmd
}

// A worker gets its arguments, its environment and nothing of the host's,
// the directory, the two pipes, the null device and fd 3; the host gets its
// exit status.
func TestStartWorkerGivesTheChildWhatAnExecCmdGives(t *testing.T) {
	fd3R, fd3W, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer fd3R.Close()
	// A descriptor of the host that is not close-on-exec.
	stray, err := unix.FcntlInt(fd3R.Fd(), unix.F_DUPFD, testStrayFD)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(stray)
	if stray != testStrayFD {
		t.Skipf("descriptor %d is in use: got %d", testStrayFD, stray)
	}

	w, stdin, stderr, err := startWorker(startProbeCmd(t), fd3W)
	fd3W.Close()
	if err != nil {
		t.Fatal(err)
	}
	if w.Process == nil || w.Process.Pid <= 0 {
		t.Fatalf("no process: %+v", w.Process)
	}
	if _, err := io.WriteString(stdin, "to stdin"); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	out := readAll(t, stderr)
	viaFD3 := readAll(t, fd3R)
	err = w.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("Wait returned %v, want exit status 7", err)
	}
	if w.ProcessState == nil || w.ProcessState.ExitCode() != 7 {
		t.Fatalf("ProcessState = %v, want exit status 7", w.ProcessState)
	}
	// Wait closed the pipes. On macOS a later close by the Manager is no
	// error; an exec.Cmd reports that close as an error.
	if err := stdin.Close(); err != nil && goruntime.GOOS == "darwin" {
		t.Fatalf("second close of stdin: %v", err)
	}

	var r startProbeReport
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("probe report %q: %v", out, err)
	}
	if len(r.Args) != 2 || r.Args[1] != "probe-argument" {
		t.Errorf("arguments = %q", r.Args)
	}
	if want := []string{testStartProbeEnv + "=1"}; !slices.Equal(r.Env, want) {
		t.Errorf("environment = %q, want %q", r.Env, want)
	}
	if r.Dir != "/" {
		t.Errorf("directory = %q, want /", r.Dir)
	}
	if r.Stdin != "to stdin" {
		t.Errorf("standard input = %q", r.Stdin)
	}
	if !r.StdoutNull {
		t.Error("standard output is not the null device")
	}
	if string(viaFD3) != "from fd 3" {
		t.Errorf("fd 3 carried %q", viaFD3)
	}
	// A forked child inherits every descriptor that is not close-on-exec.
	// posix_spawn on macOS gives the child only the named ones.
	if goruntime.GOOS == "darwin" && r.StrayOpen {
		t.Errorf("the child has descriptor %d of the host", testStrayFD)
	}
}

func TestStartWorkerReportsAKilledChild(t *testing.T) {
	w, stdin, stderr, err := startWorker(startProbeCmd(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	// The probe reads standard input to its end, so it runs until the kill.
	if err := w.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	readAll(t, stderr)
	err = w.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("Wait returned %v, want an exit error", err)
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("Wait returned %v, want the kill signal", err)
	}
	if !strings.Contains(err.Error(), "killed") {
		t.Fatalf("Wait returned %q", err)
	}
}

func TestStartWorkerReportsAMissingBinary(t *testing.T) {
	cmd := exec.Command(t.TempDir() + "/missing")
	cmd.Env = []string{}
	cmd.Dir = "/"
	w, _, _, err := startWorker(cmd, nil)
	if err == nil {
		w.Process.Kill()
		w.Wait()
		t.Fatal("startWorker started a binary that does not exist")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want a not-exist error", err)
	}
}
