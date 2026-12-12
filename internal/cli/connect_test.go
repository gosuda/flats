package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// connectAgentHint is the line that bare `flats connect` prints last.
const connectAgentHint = "`flats connect` only chooses the host. The setup commands for an agent are in `flats mcp-config`."

// runConn runs the CLI with the given FLATS_URL (empty: unset) and saved
// connection directory.
func runConn(t *testing.T, configDir, flatsURL string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	env := Env{Stdout: &out, Stderr: &errb, ConfigDir: configDir, Home: t.TempDir(), Launchd: (&fakeLaunchctl{}).run,
		Getenv: func(k string) string {
			if k == "FLATS_URL" {
				return flatsURL
			}
			return ""
		}}
	code := Run(context.Background(), args, env)
	return result{code, out.String(), errb.String()}
}

func TestConnectSavesAndIsUsedByLaterCommands(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("GET /api/flats", 200, `{"flats": []}`)
	dir := t.TempDir()

	// A pasted MCP address is reduced to the console address.
	r := runConn(t, dir, "", "connect", srv.URL+"/mcp/")
	if r.code != 0 || !strings.Contains(r.stdout, "Saved "+srv.URL+".") {
		t.Fatalf("connect: %+v", r)
	}
	if strings.Contains(r.stdout, connectAgentHint) {
		t.Errorf("saving a host printed the agent hint: %s", r.stdout)
	}
	b, err := os.ReadFile(filepath.Join(dir, "flats-client", "connection.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved savedConnection
	if err := json.Unmarshal(b, &saved); err != nil || saved.URL != srv.URL {
		t.Fatalf("saved %s %v", b, err)
	}

	// Without FLATS_URL or --url, other commands use the saved host.
	if r := runConn(t, dir, "", "list"); r.code != 0 {
		t.Fatalf("list via saved host: %+v", r)
	}
	if api.last("GET /api/flats").method == "" {
		t.Fatal("list did not reach the saved host")
	}

	r = runConn(t, dir, "", "--json", "connect")
	var shown map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &shown); err != nil || shown["url"] != srv.URL || shown["source"] != "saved" || shown["saved"] != srv.URL || shown["token_saved"] != false {
		t.Fatalf("show: %+v %v", r, err)
	}

	// Only the bare text form says that connect does not register an agent.
	r = runConn(t, dir, "", "connect")
	if !strings.Contains(r.stdout, "Flats host: "+srv.URL+" (saved in ") || !strings.HasSuffix(r.stdout, connectAgentHint+"\n") {
		t.Errorf("bare connect: %q", r.stdout)
	}

	// FLATS_URL and --url still win, in that order.
	r = runConn(t, dir, "http://env.example:1", "connect")
	if !strings.Contains(r.stdout, "http://env.example:1 (from FLATS_URL)") || !strings.Contains(r.stdout, "overrides the saved host "+srv.URL) {
		t.Fatalf("env precedence: %+v", r)
	}
	if !strings.HasSuffix(r.stdout, connectAgentHint+"\n") {
		t.Errorf("bare connect with FLATS_URL: %q", r.stdout)
	}
	r = runConn(t, dir, "http://env.example:1", "connect", "--url", "http://flag.example:2")
	if !strings.Contains(r.stdout, "http://flag.example:2 (from --url)") {
		t.Fatalf("flag precedence: %+v", r)
	}
	if !strings.HasSuffix(r.stdout, connectAgentHint+"\n") {
		t.Errorf("bare connect with --url: %q", r.stdout)
	}

	r = runConn(t, dir, "", "connect", "--clear")
	if r.code != 0 || !strings.Contains(r.stdout, DefaultURL+" (loopback default)") {
		t.Fatalf("clear: %+v", r)
	}
	// With nothing saved, bare connect shows the loopback default and the hint.
	if r := runConn(t, dir, "", "connect"); !strings.Contains(r.stdout, DefaultURL+" (loopback default)") || !strings.HasSuffix(r.stdout, connectAgentHint+"\n") {
		t.Errorf("bare connect on the loopback default: %q", r.stdout)
	}
	if strings.Contains(r.stdout, connectAgentHint) {
		t.Errorf("--clear printed the agent hint: %s", r.stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "flats-client", "connection.json")); !os.IsNotExist(err) {
		t.Fatalf("clear left the file: %v", err)
	}
}

func TestConnectRefusesHostsThatDoNotAnswer(t *testing.T) {
	dir := t.TempDir()
	api, srv := newFakeAPI(t)
	// A catch-all page, an unrelated JSON API and a missing route all answer,
	// but none of them is a Flats host.
	for _, reply := range []struct {
		code int
		body string
	}{{200, `<html>sign in</html>`}, {200, `{"status": "ok"}`}, {404, `{"error": "not found"}`}} {
		api.handle("GET /api/status", reply.code, reply.body)
		r := runConn(t, dir, "", "connect", srv.URL)
		if r.code != ExitError || !strings.Contains(r.stderr, "nothing saved") {
			t.Fatalf("%d %s: %+v", reply.code, reply.body, r)
		}
	}
	if r := runConn(t, dir, "", "connect", "http://127.0.0.1:1"); r.code != ExitError || !strings.Contains(r.stderr, "cannot reach Flats") || !strings.Contains(r.stderr, "nothing saved") {
		t.Fatalf("unreachable: %+v", r)
	}
	for _, bad := range []string{"flats.example.ts.net", "ftp://x", "https://u:p@x", "https://x/?a=1"} {
		if r := runConn(t, dir, "", "connect", bad); r.code != ExitUsage {
			t.Fatalf("%s: %+v", bad, r)
		}
	}
	if r := runConn(t, dir, "", "connect", "https://x", "--clear"); r.code != ExitUsage {
		t.Fatalf("url and --clear: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "flats-client")); !os.IsNotExist(err) {
		t.Fatalf("a refused connect wrote state: %v", err)
	}
}

func TestBrokenSavedConnectionFallsBackWithWarning(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "flats-client", "connection.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"url": "not a url"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runConn(t, dir, "", "connect")
	if r.code != 0 || !strings.Contains(r.stdout, DefaultURL+" (loopback default)") || strings.Count(r.stderr, "ignoring the saved connection") != 1 {
		t.Fatalf("%+v", r)
	}
}

// A worker has no use for the server URL and does not read the saved
// connection, so an unreadable one (as in a worker's minimal environment
// without $HOME) is not reported by every worker. Other commands, serve
// included, still report it once, with or without --url.
func TestWorkerIgnoresSavedConnection(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "flats-client", "connection.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"url": "not a url"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var ran []string
	Worker = func(args []string) error { ran = append(ran, strings.Join(args, " ")); return nil }
	Serve = func([]string) error { return nil }
	t.Cleanup(func() { Serve, Worker = nil, nil })
	for _, args := range [][]string{{"worker"}, {"worker", "x"}, {"--json", "worker"}, {"--url", "http://127.0.0.1:1", "worker"}} {
		if r := runConn(t, dir, "", args...); r.code != 0 || r.stderr != "" {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	if strings.Join(ran, ",") != ",x,," {
		t.Fatalf("worker ran with %q", ran)
	}
	for _, args := range [][]string{{"serve"}, {"--url", "http://127.0.0.1:1", "serve"}, {"version"}, {"--bogus"}, {}} {
		if r := runConn(t, dir, "", args...); strings.Count(r.stderr, "ignoring the saved connection") != 1 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
}
