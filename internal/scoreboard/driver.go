package scoreboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	driverFile   = scenarioDir + "run.mjs"
	commandLimit = 2 * time.Minute // for one command to a scenario
)

// side is one of the two builds that a scenario takes turns with: its host and
// the Node process that runs the scenario against it.
type side struct {
	host    *host
	proxies []*proxy // of a trial

	node  *exec.Cmd
	in    io.WriteCloser
	lines chan answer
	errs  *tail
}

// answer is one line of scripts/scoreboard/run.mjs: the end of a command, or a
// request for the host.
type answer struct {
	Times map[string][]float64 `json:"times"` // milliseconds by "feature/action"
	Error string               `json:"error"`
	Host  string               `json:"host"` // "stop" or "start"

	err error // the line could not be read
}

// addresses is what a scenario gets to know about its host.
type addresses struct {
	API    string `json:"api"`    // the management address
	Sites  string `json:"sites"`  // where the flats answer
	Public string `json:"public"` // for a provider that the scenario sets up
	Flats  string `json:"flats"`  // the binary
	Data   string `json:"data"`   // the data directory
	Temp   string `json:"temp"`
}

// openSide starts a host and the scenario for it. driver is the directory with
// this version of run.mjs. The caller closes the side, also after an error.
func openSide(ctx context.Context, h *host, driver, scenario string, proxied bool) (*side, error) {
	s := &side{host: h, errs: &tail{}, lines: make(chan answer)}
	ip := "127.0.0.1"
	if proxied {
		ip = "::1"
		for _, port := range []string{h.ports.api, h.ports.sites, h.ports.public} {
			p, err := newProxy(port)
			if err != nil {
				return s, err
			}
			s.proxies = append(s.proxies, p)
		}
	}
	if err := h.start(); err != nil {
		return s, err
	}
	at := func(port string) string { return "http://" + net.JoinHostPort(ip, port) }
	a := addresses{API: at(h.ports.api), Sites: at(h.ports.sites), Public: at(h.ports.public), Flats: h.flats, Data: h.data(), Temp: h.temp()}
	if err := s.startNode(filepath.Join(driver, filepath.FromSlash(driverFile)), scenario, a); err != nil {
		return s, err
	}
	_, err := s.ask(ctx, map[string]any{"prepare": a})
	return s, err
}

func (s *side) startNode(driver, scenario string, a addresses) error {
	cmd := exec.Command("node", driver, scenario)
	cmd.Dir = s.host.dir
	cmd.Env = append(s.host.env(), "FLATS_URL="+a.API)
	cmd.Stderr = s.errs
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("scenarios need Node 22 or later: %w", err)
	}
	s.node, s.in = cmd, in
	go func() {
		defer close(s.lines)
		for r := bufio.NewReader(out); ; {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return // the process ended
			}
			var a answer
			a.err = json.Unmarshal(line, &a)
			s.lines <- a
		}
	}()
	return nil
}

// run asks the scenario for the times of one run.
func (s *side) run(ctx context.Context) (map[string][]float64, error) {
	return s.ask(ctx, map[string]any{"run": true})
}

// ask sends a command and waits for its end. Meanwhile it stops and starts the
// host when the scenario wants that.
func (s *side) ask(ctx context.Context, command any) (map[string][]float64, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, commandLimit, fmt.Errorf("it took longer than %s", commandLimit))
	defer cancel()
	if err := s.tell(command); err != nil {
		return nil, err
	}
	for {
		var ended chan struct{}
		if s.host.cmd != nil {
			ended = s.host.ended
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-ended:
			return nil, s.host.failure()
		case a, ok := <-s.lines:
			switch {
			case !ok:
				return nil, fmt.Errorf("the scenario ended: %s", s.errs)
			case a.err != nil:
				return nil, fmt.Errorf("the scenario sent no valid answer: %w", a.err)
			case a.Error != "":
				return nil, errors.New(a.Error)
			case a.Host == "":
				return a.Times, nil
			}
			do := map[string]func() error{"stop": s.host.stop, "start": s.host.start}[a.Host]
			if do == nil {
				return nil, fmt.Errorf("the scenario asked for %q", a.Host)
			}
			if err := errors.Join(do(), s.tell(map[string]any{"done": a.Host})); err != nil {
				return nil, err
			}
		}
	}
}

func (s *side) tell(message any) error {
	b, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if _, err := s.in.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("the scenario ended: %s", s.errs)
	}
	return nil
}

// slow makes every answer of the host late.
func (s *side) slow(d time.Duration) {
	for _, p := range s.proxies {
		p.delay(d)
	}
}

// close ends the scenario, the host and the proxies.
func (s *side) close() error {
	var err error
	if s.node != nil {
		s.in.Close()
		s.node.Process.Kill()
		for range s.lines { // until the reader is done
		}
		_ = s.node.Wait() // it was killed
	}
	err = s.host.stop()
	for _, p := range s.proxies {
		err = errors.Join(err, p.close())
	}
	return err
}
