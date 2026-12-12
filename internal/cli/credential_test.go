package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// clientRun is one run of the CLI on a client machine: its saved connection lives in configDir, FLATS_URL is url and the
// other variables are vars.
type clientRun struct {
	configDir, url string
	vars           map[string]string
	stdin          string
	terminal       bool
}

func (c clientRun) run(t *testing.T, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	env := Env{Stdin: strings.NewReader(c.stdin), Stdout: &out, Stderr: &errb, ConfigDir: c.configDir, Home: t.TempDir(),
		Launchd: (&fakeLaunchctl{}).run, IsTerminal: func(io.Reader) bool { return c.terminal },
		Getenv: func(k string) string {
			if k == "FLATS_URL" {
				return c.url
			}
			return c.vars[k]
		}}
	code := Run(context.Background(), args, env)
	return result{code, out.String(), errb.String()}
}

// bridge runs `flats mcp` with args before the command, relays one tools/list and returns once the bridge has exited.
func (c clientRun) bridge(t *testing.T, args ...string) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan int, 1)
	go func() {
		done <- Run(context.Background(), append(args, "mcp"), Env{Stdin: inR, Stdout: outW, Stderr: io.Discard, ConfigDir: c.configDir,
			Getenv: func(k string) string {
				if k == "FLATS_URL" {
					return c.url
				}
				return c.vars[k]
			}})
		outW.Close()
	}()
	go io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	if !bufio.NewScanner(outR).Scan() {
		t.Fatalf("flats mcp %v: no reply", args)
	}
	inW.Close()
	go io.Copy(io.Discard, outR)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("flats mcp %v did not exit", args)
	}
}

// saveConnection writes the connection that `flats connect` saves.
func saveConnection(t *testing.T, configDir, url, token string) {
	t.Helper()
	b, _ := json.Marshal(savedConnection{URL: url, Token: token})
	if err := os.MkdirAll(filepath.Join(configDir, "flats-client"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "flats-client", "connection.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The CLI sends one credential per request: FLATS_TOKEN, else the local credential at its loopback address and port,
// else the token saved for the request's origin, else none; a command that is not a host command goes on without a
// local credential that it cannot read (rules 50 and 71).
func TestRequestCredential(t *testing.T) {
	api, srv := newHostAPI(t, jsonReply(200, `{"flats": []}`))
	port := portOf(t, srv.URL)
	saved := t.TempDir()
	saveConnection(t, saved, srv.URL, "flats_tk_saved")
	steps := []struct {
		what    string
		dataFor int // the port of the local credential; 0: none
		c       clientRun
		args    []string
		want    string
	}{
		{"FLATS_TOKEN first", port, clientRun{configDir: saved, url: srv.URL, vars: map[string]string{"FLATS_TOKEN": "flats_tk_env"}}, nil, "Bearer flats_tk_env"},
		{"the local credential before the saved token", port, clientRun{configDir: saved, url: srv.URL}, nil, "Bearer <local>"},
		{"the saved token for its origin", port + 1, clientRun{configDir: saved, url: srv.URL}, nil, "Bearer flats_tk_saved"},
		{"the saved token with the saved URL", 0, clientRun{configDir: saved}, nil, "Bearer flats_tk_saved"},
		{"the saved token with a trailing slash", 0, clientRun{configDir: saved, url: srv.URL + "/"}, nil, "Bearer flats_tk_saved"},
		{"not to another origin by --url", 0, clientRun{configDir: saved}, []string{"--url", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)}, ""},
		{"nothing saved", 0, clientRun{configDir: t.TempDir(), url: srv.URL}, nil, ""},
	}
	for _, s := range steps {
		_, local := hostDataDir(t, s.dataFor)
		n := len(api.sent())
		r := s.c.run(t, append(s.args, "list")...)
		got := api.sent()
		if r.code != 0 || len(got) != n+1 || got[n] != strings.Replace(s.want, "<local>", local, 1) {
			t.Errorf("%s: exit %d, sent %q, want %q; %s", s.what, r.code, got[n:], s.want, r.stderr)
		}
	}
	// Another port, and https for an http URL, are other origins.
	for _, other := range []string{"http://127.0.0.1:" + strconv.Itoa(port+1), "https://" + strings.TrimPrefix(srv.URL, "http://")} {
		a := &app{env: Env{ConfigDir: saved}, url: other}
		if got := a.savedToken(); got != "" {
			t.Errorf("%s: the saved token is chosen", other)
		}
	}
}

// A request follows a redirect to the same origin with its credential, and to another origin (here another port of
// the loopback address) without it, also at a later hop within that other origin, which is the origin of the hop
// before and not of the request: a command, the check of `flats connect` and a message of `flats mcp` (rule 71).
func TestRequestRedirects(t *testing.T) {
	other, otherSrv := newHostAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("hop") == "other" {
			http.Redirect(w, r, r.URL.Path+"?hop=again", http.StatusTemporaryRedirect)
			return
		}
		switch r.URL.Path {
		case "/api/status":
			jsonReply(200, `{"ok": true, "upload_max_bytes": 1000}`)(w, r)
		case "/mcp":
			jsonReply(200, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)(w, r)
		default:
			jsonReply(200, `{"flats": []}`)(w, r)
		}
	})
	api, srv := newHostAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("hop") {
		case "":
			http.Redirect(w, r, r.URL.Path+"?hop=same", http.StatusTemporaryRedirect)
		case "same":
			http.Redirect(w, r, otherSrv.URL+r.URL.Path+"?hop=other", http.StatusTemporaryRedirect)
		}
	})
	hostDataDir(t, 0)
	saved := t.TempDir()
	saveConnection(t, saved, srv.URL, "flats_tk_saved")
	byEnv := clientRun{configDir: t.TempDir(), url: srv.URL, vars: map[string]string{"FLATS_TOKEN": "flats_tk_saved"}}
	for _, c := range []struct {
		what string
		run  func() int
	}{
		{"list with the saved token", func() int { return clientRun{configDir: saved}.run(t, "list").code }},
		{"list with FLATS_TOKEN", func() int { return byEnv.run(t, "list").code }},
		{"connect --token-stdin", func() int {
			return clientRun{configDir: t.TempDir(), stdin: "flats_tk_saved\n"}.run(t, "connect", srv.URL, "--token-stdin").code
		}},
		{"mcp with the saved token", func() int { clientRun{configDir: saved, url: srv.URL}.bridge(t); return 0 }},
	} {
		api.mu.Lock()
		api.auths = nil
		api.mu.Unlock()
		other.mu.Lock()
		other.auths = nil
		other.mu.Unlock()
		if code := c.run(); code != 0 {
			t.Fatalf("%s: exit %d", c.what, code)
		}
		if got := api.sent(); len(got) != 2 || got[0] != "Bearer flats_tk_saved" || got[1] != "Bearer flats_tk_saved" {
			t.Errorf("%s, same origin: sent %q", c.what, got)
		}
		if got := other.sent(); len(got) != 2 || got[0] != "" || got[1] != "" {
			t.Errorf("%s, another origin: sent %q", c.what, got)
		}
	}
}

// tokenHost answers /api/status 401 with the Bearer challenge unless the request sends good.
func tokenHost(good string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+good {
			challenge := `Bearer realm="flats"`
			if auth != "" {
				challenge += `, error="invalid_token"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			jsonReply(401, `{"error": "a client token is needed", "category": "unauthenticated"}`)(w, r)
			return
		}
		jsonReply(200, `{"ok": true, "upload_max_bytes": 1000}`)(w, r)
	}
}

// `flats connect URL` asks for a token when the host answers 401 with the Bearer challenge: from standard input with
// --token-stdin, from the terminal without one, and never from a pipe. It saves the token with the URL in a file of
// mode 0600 after the host accepts it, shows whether one is saved and never the token, and --clear removes both (rule
// 68).
func TestConnectSavesAToken(t *testing.T) {
	const good = "flats_tk_good-value"
	_, srv := newHostAPI(t, tokenHost(good))
	dir := t.TempDir()
	path := filepath.Join(dir, "flats-client", "connection.json")
	savedToken := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return "(none)"
		}
		if err != nil {
			t.Fatal(err)
		}
		var c savedConnection
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		return c.Token
	}
	noToken := func(what string, r result) {
		t.Helper()
		if strings.Contains(r.stdout+r.stderr, "good-value") {
			t.Errorf("%s printed the token: %s %s", what, r.stdout, r.stderr)
		}
	}

	r := clientRun{configDir: dir}.run(t, "connect", srv.URL)
	if r.code == 0 || !strings.Contains(r.stderr, "needs a client token") || !strings.Contains(r.stderr, "--token-stdin") || savedToken() != "(none)" {
		t.Fatalf("without a terminal: %+v %s", r, savedToken())
	}
	r = clientRun{configDir: dir, stdin: "flats_tk_wrong\n"}.run(t, "connect", srv.URL, "--token-stdin")
	if r.code == 0 || !strings.Contains(r.stderr, "refused the client token") || savedToken() != "(none)" {
		t.Fatalf("a refused token: %+v", r)
	}
	r = clientRun{configDir: dir, stdin: good + "\n"}.run(t, "connect", srv.URL, "--token-stdin")
	noToken("--token-stdin", r)
	if r.code != 0 || savedToken() != good || !strings.Contains(r.stdout, "Client token: saved for "+srv.URL) {
		t.Fatalf("--token-stdin: %+v", r)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("mode %v %v", fi.Mode(), err)
		}
	}
	r = clientRun{configDir: dir}.run(t, "connect")
	noToken("connect", r)
	if r.code != 0 || !strings.Contains(r.stdout, "Client token: saved for "+srv.URL) {
		t.Errorf("connect: %+v", r)
	}
	r = clientRun{configDir: dir}.run(t, "--json", "connect")
	noToken("connect --json", r)
	var shown map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &shown); err != nil || shown["token_saved"] != true {
		t.Errorf("connect --json: %+v %v", r, err)
	}
	if r := (clientRun{configDir: dir}).run(t, "connect", "--clear"); r.code != 0 || savedToken() != "(none)" {
		t.Fatalf("--clear: %+v", r)
	}
	r = clientRun{configDir: dir, stdin: good + "\n", terminal: true}.run(t, "connect", srv.URL)
	noToken("the prompt", r)
	if r.code != 0 || savedToken() != good {
		t.Fatalf("the prompt: %+v", r)
	}
	// A host that needs no token: saving its URL drops the saved token.
	_, open := newHostAPI(t, jsonReply(200, `{"ok": true, "upload_max_bytes": 1000}`))
	if r := (clientRun{configDir: dir}).run(t, "connect", open.URL); r.code != 0 || savedToken() != "" || !strings.Contains(r.stdout, "Client token: none saved.") {
		t.Errorf("a host without a token: %+v %q", r, savedToken())
	}
	for _, args := range [][]string{{"connect", "--clear", "--token-stdin"}, {"connect", "--token-stdin"}, {"connect", srv.URL, "--clear"}} {
		if r := (clientRun{configDir: dir}).run(t, args...); r.code != 2 {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

// `flats mcp` relays with FLATS_TOKEN, else the token saved for the host's origin, and never with the local credential,
// also on the host (rules 69 and 71).
func TestMCPBridgeSendsTheToken(t *testing.T) {
	api, srv := newHostAPI(t, jsonReply(200, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
	hostDataDir(t, portOf(t, srv.URL))
	saved := t.TempDir()
	saveConnection(t, saved, srv.URL, "flats_tk_saved")
	for _, c := range []struct {
		what string
		run  clientRun
		args []string
		want string
	}{
		{"FLATS_TOKEN", clientRun{configDir: saved, url: srv.URL, vars: map[string]string{"FLATS_TOKEN": "flats_tk_env"}}, nil, "Bearer flats_tk_env"},
		{"the saved token", clientRun{configDir: saved, url: srv.URL}, nil, "Bearer flats_tk_saved"},
		{"only the local credential", clientRun{configDir: t.TempDir(), url: srv.URL}, nil, ""},
		{"the saved token to another origin by --url", clientRun{configDir: saved}, []string{"--url", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)}, ""},
	} {
		n := len(api.sent())
		c.run.bridge(t, c.args...)
		if got := api.sent(); len(got) <= n || got[n] != c.want {
			t.Errorf("%s: sent %q, want %q", c.what, got[n:], c.want)
		}
	}
}

// `flats mcp-config` prints, for a host that is not at a loopback address, the header form of each client with a
// placeholder and never a token, and says that the host does not require a token yet. A loopback address has the
// scheme http (rules 50 and 72).
func TestMCPConfigTokenForms(t *testing.T) {
	saved := t.TempDir()
	saveConnection(t, saved, "https://flats.example.org", "flats_tk_saved")
	c := clientRun{configDir: saved, vars: map[string]string{"FLATS_TOKEN": "flats_tk_env"}}
	r := c.run(t, "mcp-config")
	for _, want := range []string{
		`claude mcp add --transport http flats https://flats.example.org/mcp --header "Authorization: Bearer <token>"`,
		`bearer_token_env_var = "FLATS_TOKEN"`,
		`"Authorization": "Bearer <token>"`,
		`"servers": {`,
		"flats token create NAME --scope agent",
		"flats connect https://flats.example.org --token-stdin",
		"The host does not require one yet.",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("missing %q:\n%s", want, r.stdout)
		}
	}
	r2 := c.run(t, "--json", "mcp-config")
	var v map[string]any
	if err := json.Unmarshal([]byte(r2.stdout), &v); err != nil || v["with_token"] == nil {
		t.Errorf("--json: %v %s", err, r2.stdout)
	} else if note, _ := v["with_token"].(map[string]any)["note"].(string); !strings.Contains(note, "The host does not require one yet.") {
		t.Errorf("--json: the note %q", note)
	}
	for _, out := range []string{r.stdout + r.stderr, r2.stdout + r2.stderr} {
		if strings.Contains(out, "flats_tk_") {
			t.Errorf("a token is printed:\n%s", out)
		}
	}
	for _, u := range []string{"http://127.0.0.1:7878", "http://localhost:7878", "http://[::1]:7878"} {
		r := clientRun{configDir: t.TempDir()}.run(t, "mcp-config", "--url", u)
		r2 := clientRun{configDir: t.TempDir()}.run(t, "--json", "mcp-config", "--url", u)
		if strings.Contains(r.stdout, "<token>") || strings.Contains(r2.stdout, "with_token") {
			t.Errorf("%s prints the token forms", u)
		}
	}
	if r := (clientRun{configDir: t.TempDir()}).run(t, "mcp-config", "--url", "http://127.0.0.1.example.test:7878"); !strings.Contains(r.stdout, "<token>") {
		t.Errorf("a name that starts with 127.0.0.1 is loopback:\n%s", r.stdout)
	}
	if r := (clientRun{configDir: t.TempDir()}).run(t, "mcp-config", "--url", "https://localhost:7878"); !strings.Contains(r.stdout, "<token>") {
		t.Errorf("https://localhost is loopback:\n%s", r.stdout)
	}
}
