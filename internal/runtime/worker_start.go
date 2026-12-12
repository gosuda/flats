package runtime

import (
	"os"
	"sync"
)

// workerProc is a started worker process. It has the fields of an exec.Cmd
// that the Manager reads.
type workerProc struct {
	Process      *os.Process
	ProcessState *os.ProcessState // set by Wait
	wait         func() (*os.ProcessState, error)
}

// Wait waits for the process to exit and records its state. It returns the
// error that an exec.Cmd returns for the same exit, and it closes the host's
// ends of the pipes, so every read of standard error must come first.
func (w *workerProc) Wait() error {
	st, err := w.wait()
	w.ProcessState = st
	return err
}

// onceFile closes its file one time: the Manager and Wait both close a pipe.
type onceFile struct {
	*os.File
	once sync.Once
	err  error
}

func (f *onceFile) Close() error {
	f.once.Do(func() { f.err = f.File.Close() })
	return f.err
}
