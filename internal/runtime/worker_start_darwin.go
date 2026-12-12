package runtime

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// posixSpawnCloexecDefault is POSIX_SPAWN_CLOEXEC_DEFAULT from <spawn.h>: the
// child keeps only the descriptors that the file actions name.
const posixSpawnCloexecDefault = 0x4000

// spawnLib holds the libSystem functions that posix_spawn needs.
type spawnLib struct {
	spawn, attrInit, attrDestroy, attrSetFlags     uintptr
	actionsInit, actionsDestroy, addDup2, addChdir uintptr
}

var loadSpawnLib = sync.OnceValues(func() (*spawnLib, error) {
	l := &spawnLib{}
	for name, fn := range map[string]*uintptr{
		"posix_spawn":                      &l.spawn,
		"posix_spawnattr_init":             &l.attrInit,
		"posix_spawnattr_destroy":          &l.attrDestroy,
		"posix_spawnattr_setflags":         &l.attrSetFlags,
		"posix_spawn_file_actions_init":    &l.actionsInit,
		"posix_spawn_file_actions_destroy": &l.actionsDestroy,
		"posix_spawn_file_actions_adddup2": &l.addDup2,
	} {
		addr, err := purego.Dlsym(purego.RTLD_DEFAULT, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		*fn = addr
	}
	// macOS 26 named the call without the _np suffix and deprecated the old
	// name. Earlier systems have only the old name.
	var err error
	if l.addChdir, err = purego.Dlsym(purego.RTLD_DEFAULT, "posix_spawn_file_actions_addchdir"); err != nil {
		if l.addChdir, err = purego.Dlsym(purego.RTLD_DEFAULT, "posix_spawn_file_actions_addchdir_np"); err != nil {
			return nil, fmt.Errorf("posix_spawn_file_actions_addchdir_np: %w", err)
		}
	}
	return l, nil
})

// startWorker starts cmd with a pipe to its standard input and a pipe from
// its standard error. lf, when not nil, is the child's fd 3. Standard output
// goes to the null device.
//
// It calls posix_spawn and never forks. A forked child of this process runs
// the atfork handlers of the system libraries before it execs, and the one of
// Network.framework can stay in them forever (golang/go#56784): the worker
// then never starts. posix_spawn makes the new process in the kernel, so no
// code of this process runs in the child.
func startWorker(cmd *exec.Cmd, lf *os.File) (*workerProc, io.WriteCloser, io.ReadCloser, error) {
	if cmd.Err != nil {
		return nil, nil, nil, cmd.Err
	}
	lib, err := loadSpawnLib()
	if err != nil {
		return nil, nil, nil, err
	}
	// A relative path names a file below the child's directory, as it does
	// for an exec.Cmd. Both become absolute here, so the result does not
	// depend on the order in which the kernel applies them.
	dir, path := cmd.Dir, cmd.Path
	if dir != "" {
		if dir, err = filepath.Abs(dir); err != nil {
			return nil, nil, nil, err
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
	}
	pathp, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, nil, nil, err
	}
	argv, err := syscall.SlicePtrFromStrings(cmd.Args)
	if err != nil {
		return nil, nil, nil, err
	}
	envp, err := syscall.SlicePtrFromStrings(cmd.Environ())
	if err != nil {
		return nil, nil, nil, err
	}

	var closers []io.Closer
	closeAll := func() {
		for _, c := range closers {
			c.Close()
		}
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	closers = append(closers, stdinR, stdinW)
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	closers = append(closers, stderrR, stderrW)
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	closers = append(closers, null)

	// The child's descriptors, by number.
	files := []*os.File{stdinR, null, stderrW}
	if lf != nil {
		files = append(files, lf)
	}
	fds := make([]int, len(files))
	for i, f := range files {
		fds[i] = int(f.Fd())
	}
	moved, err := liftDescriptors(fds, len(files))
	closers = append(closers, moved...)
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}

	// posix_spawn_file_actions_t and posix_spawnattr_t are pointers that the
	// init calls set and the destroy calls free.
	var actions, attr uintptr
	if errno := spawnCall(lib.actionsInit, uintptr(unsafe.Pointer(&actions))); errno != 0 {
		closeAll()
		return nil, nil, nil, os.NewSyscallError("posix_spawn_file_actions_init", errno)
	}
	defer spawnCall(lib.actionsDestroy, uintptr(unsafe.Pointer(&actions)))
	if errno := spawnCall(lib.attrInit, uintptr(unsafe.Pointer(&attr))); errno != 0 {
		closeAll()
		return nil, nil, nil, os.NewSyscallError("posix_spawnattr_init", errno)
	}
	defer spawnCall(lib.attrDestroy, uintptr(unsafe.Pointer(&attr)))
	if errno := spawnCall(lib.attrSetFlags, uintptr(unsafe.Pointer(&attr)), posixSpawnCloexecDefault); errno != 0 {
		closeAll()
		return nil, nil, nil, os.NewSyscallError("posix_spawnattr_setflags", errno)
	}
	for i, fd := range fds {
		if errno := spawnCall(lib.addDup2, uintptr(unsafe.Pointer(&actions)), uintptr(fd), uintptr(i)); errno != 0 {
			closeAll()
			return nil, nil, nil, os.NewSyscallError("posix_spawn_file_actions_adddup2", errno)
		}
	}
	if dir != "" {
		dirp, err := syscall.BytePtrFromString(dir)
		if err != nil {
			closeAll()
			return nil, nil, nil, err
		}
		errno := spawnCall(lib.addChdir, uintptr(unsafe.Pointer(&actions)), uintptr(unsafe.Pointer(dirp)))
		goruntime.KeepAlive(dirp)
		if errno != 0 {
			closeAll()
			return nil, nil, nil, os.NewSyscallError("posix_spawn_file_actions_addchdir", errno)
		}
	}

	var pid int32
	errno := spawnCall(lib.spawn,
		uintptr(unsafe.Pointer(&pid)),
		uintptr(unsafe.Pointer(pathp)),
		uintptr(unsafe.Pointer(&actions)),
		uintptr(unsafe.Pointer(&attr)),
		uintptr(unsafe.Pointer(&argv[0])),
		uintptr(unsafe.Pointer(&envp[0])))
	goruntime.KeepAlive(argv)
	goruntime.KeepAlive(envp)
	goruntime.KeepAlive(files)
	if errno != 0 {
		closeAll()
		return nil, nil, nil, &os.PathError{Op: "posix_spawn", Path: path, Err: errno}
	}
	// The child holds its ends now. The host keeps the other two.
	for _, c := range closers {
		if c != io.Closer(stdinW) && c != io.Closer(stderrR) {
			c.Close()
		}
	}
	process, err := os.FindProcess(int(pid))
	if err != nil {
		stdinW.Close()
		stderrR.Close()
		return nil, nil, nil, err
	}
	stdin, stderr := &onceFile{File: stdinW}, &onceFile{File: stderrR}
	w := &workerProc{Process: process}
	w.wait = func() (*os.ProcessState, error) {
		st, err := process.Wait()
		stdin.Close()
		stderr.Close()
		if err == nil && !st.Success() {
			err = &exec.ExitError{ProcessState: st}
		}
		return st, err
	}
	return w, stdin, stderr, nil
}

// liftDescriptors replaces each descriptor of fds below min with a
// close-on-exec duplicate at min or above, and returns the duplicates. The
// child's descriptor i comes from fds[i] through a dup2, so a source below
// the targets would be replaced by an earlier dup2 before its own dup2 reads
// it.
func liftDescriptors(fds []int, min int) ([]io.Closer, error) {
	var moved []io.Closer
	for i, fd := range fds {
		if fd >= min {
			continue
		}
		d, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, min)
		if err != nil {
			return moved, os.NewSyscallError("fcntl", err)
		}
		moved = append(moved, os.NewFile(uintptr(d), "worker descriptor"))
		fds[i] = d
	}
	return moved, nil
}

// spawnCall calls one function of the posix_spawn family. These functions
// return the error number as a C int and do not set errno.
//
//go:uintptrescapes
func spawnCall(fn uintptr, args ...uintptr) syscall.Errno {
	r, _, _ := purego.SyscallN(fn, args...)
	return syscall.Errno(uint32(r))
}
