package scoreboard

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func unix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the runner refuses to measure on Windows")
	}
}

func testDir(t *testing.T) string {
	t.Helper()
	dir, err := tempDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// Without each of these flags a host would use the data, the ports or the
// networks of an installed one.
func TestHostCommandLine(t *testing.T) {
	unix(t)
	t.Setenv("FLATS_DATA", "/somewhere/else")
	t.Setenv("FLATS_TOKEN", "secret")
	t.Setenv("FLATS_CONFIG", "/somewhere/else/config.json")
	dir := testDir(t)
	h, err := newHost("/builds/flats", dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := h.command()
	want := []string{
		"/builds/flats", "serve", "--network", "local", "--portal=false", "--data", filepath.Join(dir, "data"),
		"--listen", "127.0.0.1:" + h.ports.api, "--local-addr", "127.0.0.1:" + h.ports.sites,
	}
	if !slices.Equal(cmd.Args, want) {
		t.Errorf("command %q\nwant %q", cmd.Args, want)
	}
	wantEnv := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "home"), "TMPDIR=" + filepath.Join(dir, "tmp")}
	if !slices.Equal(cmd.Env, wantEnv) {
		t.Errorf("environment %q\nwant %q", cmd.Env, wantEnv)
	}
	// internal/runtime puts the sockets elsewhere when the path is longer.
	if run := filepath.Join(h.data(), "run"); len(run)+24 > 100 {
		t.Errorf("%s is too long for the sockets of workers", run)
	}
	ports := []string{h.ports.api, h.ports.sites, h.ports.public}
	slices.Sort(ports)
	if len(slices.Compact(ports)) != 3 || slices.Contains(ports, "7878") || slices.Contains(ports, "7879") {
		t.Errorf("ports %+v", h.ports)
	}
}

// script writes a program that stands in for a host or a driver.
func script(t *testing.T, dir, name, text string) string {
	t.Helper()
	name = filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestSideWithADriver(t *testing.T) {
	unix(t)
	t.Setenv("FLATS_TOKEN", "secret")
	t.Setenv("FLATS_CONFIG", "/somewhere/else/config.json")
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	const waits = "#!/bin/sh\nexec sleep 60\n"
	const answers = `
import { createInterface } from 'node:readline';
const say = (m) => process.stdout.write(JSON.stringify(m) + '\n');
const lines = createInterface({ input: process.stdin })[Symbol.asyncIterator]();
const next = async () => JSON.parse((await lines.next()).value);
const { prepare } = await next();
`
	for name, c := range map[string]struct {
		host, driver string
		want         string // the error, or the times
	}{
		"times": {waits, answers + `say({ times: {} }); await next(); say({ times: { 'a/b': [1.5, 2] } });`, "map[a/b:[1.5 2]]"},
		"stops and starts the host": {waits, answers + `
say({ times: {} });
await next();
say({ host: 'stop' }); const one = await next();
say({ host: 'start' }); const two = await next();
say({ times: { [one.done + two.done]: [1] } });`, "map[stopstart:[1]]"},
		"what it gets": {waits, answers + `
say({ times: {} });
await next();
const names = Object.keys(prepare).join();
const own = [prepare.api, prepare.sites, prepare.public].every((a) => /^http:\/\/127\.0\.0\.1:\d+$/.test(a));
say({ times: { [names + own + (process.env.FLATS_URL === prepare.api) + (process.env.HOME !== '` + os.Getenv("HOME") + `') + Object.keys(process.env).filter((n) => n.startsWith('FLATS'))]: [1] } });`,
			"map[api,sites,public,flats,data,temptruetruetrueFLATS_URL:[1]]"},
		"an error":              {waits, answers + `say({ error: 'no page' });`, "no page"},
		"another request":       {waits, answers + `say({ host: 'reboot' });`, `the scenario asked for "reboot"`},
		"no JSON":               {waits, answers + `process.stdout.write('hello\n'); await next();`, "the scenario sent no valid answer: invalid character 'h' looking for beginning of value"},
		"a driver that ends":    {waits, answers + `console.error('out of memory'); process.exit(1);`, "the scenario ended: out of memory"},
		"a host that ends":      {"#!/bin/sh\necho no space left >&2\n", answers + `await next();`, "the host ended: no space left"},
		"a host that is silent": {"#!/bin/sh\n", answers + `await next();`, "the host ended: it printed nothing"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := testDir(t)
			h, err := newHost(script(t, dir, "flats", c.host), filepath.Join(dir, "1"))
			if err != nil {
				t.Fatal(err)
			}
			script(t, dir, driverFile, "'use strict';\n"+c.driver)
			s, err := openSide(t.Context(), h, dir, "unused.mjs", false)
			got := message(err)
			if err == nil {
				times, err := s.run(t.Context())
				if got = message(err); err == nil {
					got = fmt.Sprint(times)
				}
			}
			host, node := h.cmd, s.node
			if err := s.close(); err != nil {
				t.Error(err)
			}
			if got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
			for _, cmd := range []*exec.Cmd{host, node} {
				if cmd != nil && cmd.ProcessState == nil {
					t.Errorf("%s still runs", cmd.Path)
				}
			}
		})
	}
}

func TestSideEndsWithTheCall(t *testing.T) {
	unix(t)
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir := testDir(t)
	h, err := newHost(script(t, dir, "flats", "#!/bin/sh\nexec sleep 60\n"), filepath.Join(dir, "1"))
	if err != nil {
		t.Fatal(err)
	}
	script(t, dir, driverFile, "'use strict';\nsetInterval(() => {}, 1000);\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	s, err := openSide(ctx, h, dir, "unused.mjs", false)
	if err == nil || ctx.Err() == nil {
		t.Errorf("an interrupted call: %v", err)
	}
	cmd := h.cmd
	if err := s.close(); err != nil {
		t.Error(err)
	}
	if err := cmd.Process.Signal(syscall.Signal(0)); err == nil {
		t.Error("the host still runs")
	}
}

func TestFreePort(t *testing.T) {
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}

func TestTail(t *testing.T) {
	out := &tail{}
	for range 3000 {
		out.Write([]byte("ab"))
	}
	out.Write([]byte("the end\n"))
	if got := out.String(); len(got) > 4<<10 || !strings.HasSuffix(got, "abthe end") {
		t.Errorf("kept %d bytes, ending with %q", len(got), got[len(got)-20:])
	}
}
