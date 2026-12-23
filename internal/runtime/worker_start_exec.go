//go:build !darwin

package runtime

import (
	"io"
	"os"
	"os/exec"
)

// startWorker starts cmd with a pipe to its standard input and a pipe from
// its standard error. lf, when not nil, is the child's fd 3. Standard output
// goes to the null device.
func startWorker(cmd *exec.Cmd, lf *os.File) (*workerProc, io.WriteCloser, io.ReadCloser, error) {
	if lf != nil {
		cmd.ExtraFiles = []*os.File{lf} // fd 3
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		stdin.Close()
		return nil, nil, nil, err
	}
	cmd.Stdout = nil // the null device
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, err
	}
	w := &workerProc{Process: cmd.Process}
	w.wait = func() (*os.ProcessState, error) {
		err := cmd.Wait()
		return cmd.ProcessState, err
	}
	return w, stdin, stderr, nil
}
