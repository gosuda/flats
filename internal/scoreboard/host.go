package scoreboard

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const stopWait = 30 * time.Second

// host is a Flats host for one side of a measurement. It keeps everything
// below dir and listens on loopback only.
type host struct {
	flats string // the binary
	dir   string // absolute and short, see tempDir
	ports hostPorts

	cmd    *exec.Cmd
	output *tail
	ended  chan struct{} // closed when the process ended
}

// hostPorts are the ports of one host on 127.0.0.1.
type hostPorts struct{ api, sites, public string }

// tempDir makes the directory that holds everything of one call. It lies in
// /tmp, because the path of a socket can have about 100 characters only and the
// hosts keep the sockets of their workers in their data directories.
func tempDir() (string, error) {
	dir, err := os.MkdirTemp("/tmp", "scoreboard-")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func newHost(flats, dir string) (*host, error) {
	h := &host{flats: flats, dir: dir}
	for _, name := range []string{h.data(), h.home(), h.temp()} {
		if err := os.MkdirAll(name, 0o700); err != nil {
			return nil, err
		}
	}
	for _, port := range []*string{&h.ports.api, &h.ports.sites, &h.ports.public} {
		var err error
		if *port, err = freePort(); err != nil {
			return nil, err
		}
	}
	return h, nil
}

func (h *host) data() string { return filepath.Join(h.dir, "data") }
func (h *host) home() string { return filepath.Join(h.dir, "home") }
func (h *host) temp() string { return filepath.Join(h.dir, "tmp") }

// freePort finds a port that nobody uses, on 127.0.0.1 for the host and on ::1
// for the proxy of a trial, if this machine has that address.
func freePort() (string, error) {
	for range 100 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		_, port, err := net.SplitHostPort(l.Addr().String())
		six, taken := net.Listen("tcp", net.JoinHostPort("::1", port))
		if taken == nil {
			taken = six.Close()
		}
		if err := errors.Join(err, l.Close()); err != nil {
			return "", err
		}
		if !errors.Is(taken, syscall.EADDRINUSE) {
			return port, nil
		}
	}
	return "", errors.New("found no free port on loopback")
}

// command is the only place that starts a host. Without --data it would serve
// the data of an installed one.
func (h *host) command() *exec.Cmd {
	cmd := exec.Command(h.flats, "serve", "--network", "local", "--portal=false",
		"--data", h.data(),
		"--listen", net.JoinHostPort("127.0.0.1", h.ports.api),
		"--local-addr", net.JoinHostPort("127.0.0.1", h.ports.sites))
	cmd.Dir = h.dir
	cmd.Env = h.env()
	return cmd
}

// env leads nothing that it starts to an installed host or to files of the
// user.
func (h *host) env() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.home(), "TMPDIR=" + h.temp()}
}

func (h *host) start() error {
	if h.cmd != nil {
		return errors.New("the host runs already")
	}
	cmd, out := h.command(), &tail{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = cmd.Wait() // the end itself is what matters; failure tells why
	}()
	h.cmd, h.output, h.ended = cmd, out, ended
	return nil
}

// stop ends the host and waits for it. It does nothing when none runs.
func (h *host) stop() error {
	if h.cmd == nil {
		return nil
	}
	cmd := h.cmd
	h.cmd = nil
	// An error means that the host ended before, which ended shows, too.
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-h.ended:
		return nil
	case <-time.After(stopWait):
		err := cmd.Process.Kill()
		<-h.ended
		return errors.Join(fmt.Errorf("the host did not stop within %s", stopWait), err)
	}
}

// failure says why the host ended by itself.
func (h *host) failure() error {
	return fmt.Errorf("the host ended: %s", h.output)
}

// tail keeps the last part of what a process prints.
type tail struct {
	mu   sync.Mutex
	text []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = append(t.text, b...)
	if over := len(t.text) - 4<<10; over > 0 {
		t.text = append(t.text[:0], t.text[over:]...)
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if text := strings.TrimSpace(string(t.text)); text != "" {
		return text
	}
	return "it printed nothing"
}
