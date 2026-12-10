package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/core"
)

// hostAPI is a host that records the Authorization header of each request.
type hostAPI struct {
	mu    sync.Mutex
	auths []string
	bodys [][]byte
	reply http.HandlerFunc
}

func newHostAPI(t *testing.T, reply http.HandlerFunc) (*hostAPI, *httptest.Server) {
	h := &hostAPI{reply: reply}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.auths = append(h.auths, r.Header.Get("Authorization"))
		h.bodys = append(h.bodys, body)
		h.mu.Unlock()
		h.reply(w, r)
	}))
	t.Cleanup(srv.Close)
	return h, srv
}

func (h *hostAPI) sent() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.auths...)
}

func jsonReply(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

func portOf(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// hostDataDir points DataDir at a new data directory and writes a local credential for port into it; port 0 writes
// none.
func hostDataDir(t *testing.T, port int) (dir, value string) {
	t.Helper()
	dir = t.TempDir()
	if port != 0 {
		var err error
		if value, err = core.WriteLocalCredential(dir, port); err != nil {
			t.Fatal(err)
		}
	}
	old := DataDir
	DataDir = func(string, string) (string, error) { return dir, nil }
	t.Cleanup(func() { DataDir = old })
	return dir, value
}

// runHost runs a command against hostURL with the environment vars.
func runHost(t *testing.T, hostURL, stdin string, vars map[string]string, args ...string) result {
	t.Helper()
	return runHostIn(t, hostURL, strings.NewReader(stdin), vars, args...)
}

// runHostIn is runHost with stdin as a reader.
func runHostIn(t *testing.T, hostURL string, stdin io.Reader, vars map[string]string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	env := Env{Stdin: stdin, Stdout: &out, Stderr: &errb, Home: t.TempDir(), ConfigDir: t.TempDir(),
		Launchd: (&fakeLaunchctl{}).run}
	env.Getenv = func(k string) string {
		if k == "FLATS_URL" {
			return hostURL
		}
		return vars[k]
	}
	code := Run(context.Background(), args, env)
	return result{code, out.String(), errb.String()}
}

// A usage error exits 2 before any request; the local credential is there, so a command that skipped its check would
// call the host.
func TestHostCommandUsage(t *testing.T) {
	api, srv := newHostAPI(t, jsonReply(200, `{}`))
	hostDataDir(t, portOf(t, srv.URL))
	for _, args := range [][]string{
		{"auth"},
		{"auth", "bogus"},
		{"auth", "status", "extra"},
		{"auth", "oidc"},
		{"auth", "oidc", "bogus"},
		{"auth", "oidc", "set", "--issuer", "https://id.example.test", "--client-id", "flats"},
		{"auth", "oidc", "set", "--client-id", "flats", "--allow", "a@example.test"},
		{"auth", "oidc", "allow"},
		{"auth", "oidc", "allow", "add"},
		{"auth", "oidc", "allow", "put", "a@example.test"},
		{"auth", "oidc", "off", "now"},
		{"auth", "oidc", "secret"},
		{"auth", "oidc", "secret", "set", "--issuer", "https://id.example.test"},
		{"auth", "oidc", "secret", "rm", "x"},
		{"token"},
		{"token", "bogus"},
		{"token", "create", "--scope", "agent"},
		{"token", "create", "ci"},
		{"token", "ls", "ci"},
		{"token", "revoke"},
		{"token", "revoke", ""},
		{"token", "revoke", "a", "b"},
	} {
		if r := runHost(t, srv.URL, "", nil, args...); r.code != ExitUsage {
			t.Errorf("%v: exit %d, stderr %s", args, r.code, r.stderr)
		}
	}
	if r := runHost(t, srv.URL, "", nil, "token", "revoke", ""); !strings.Contains(r.stderr, "the token name is empty") {
		t.Errorf("revoke of an empty name: %s", r.stderr)
	}
	if n := len(api.sent()); n != 0 {
		t.Errorf("the usage errors made %d calls", n)
	}
	for _, name := range []string{"auth", "token"} {
		r := runHost(t, srv.URL, "", nil, "help", name)
		if r.code != 0 || !strings.Contains(r.stdout, "usage: flats "+name) || !strings.Contains(r.stdout, "works only on the host") ||
			!strings.Contains(r.stdout, core.NotUsedYet) {
			t.Errorf("help %s: %d %s", name, r.code, r.stdout)
		}
	}
}

func TestAtLocalCredential(t *testing.T) {
	for _, c := range []struct {
		url  string
		port int
		want bool
	}{
		{"http://127.0.0.1:7878", 7878, true},
		{"http://127.0.0.2:7878/", 7878, true},
		{"http://[::1]:7878", 7878, true},
		{"http://localhost:7878", 7878, true},
		{"http://LocalHost:7878", 7878, true},
		{"http://127.0.0.1", 80, true},
		{"http://127.0.0.1", 7878, false},
		{"http://127.0.0.1:7879", 7878, false},
		{"https://localhost:7878", 7878, false},
		{"http://127.0.0.1.example.test:7878", 7878, false},
		{"http://localhost.example.test:7878", 7878, false},
		{"http://10.0.0.1:7878", 7878, false},
		{"http://flats.example.ts.net:7878", 7878, false},
		{"http://user@127.0.0.1:7878", 7878, true},
		{"::not a url", 7878, false},
	} {
		if got := atLocalCredential(c.url, c.port); got != c.want {
			t.Errorf("atLocalCredential(%q, %d) = %v, want %v", c.url, c.port, got, c.want)
		}
	}
}

func TestHostCredentialChoice(t *testing.T) {
	api, srv := newHostAPI(t, jsonReply(200, `{"oidc": null, "loopback": "open", "sessions": 0, "tokens": 0}`))
	_, value := hostDataDir(t, portOf(t, srv.URL))

	if r := runHost(t, srv.URL, "", nil, "auth", "status"); r.code != 0 || !strings.Contains(r.stdout, "Console sign-in: off") {
		t.Fatalf("status: %d %s %s", r.code, r.stdout, r.stderr)
	}
	// FLATS_TOKEN wins over the local credential, and the CLI then does not need the data directory.
	DataDir = nil
	if r := runHost(t, srv.URL, "", map[string]string{"FLATS_TOKEN": "flats_tk_x"}, "auth", "status"); r.code != 0 {
		t.Fatalf("status with FLATS_TOKEN: %d %s", r.code, r.stderr)
	}
	if got, want := api.sent(), []string{"Bearer " + value, "Bearer flats_tk_x"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("sent %q, want %q", got, want)
	}

	// A local credential for another port is not sent.
	hostDataDir(t, portOf(t, srv.URL)+1)
	runHost(t, srv.URL, "", nil, "auth", "status")
	if got := api.sent(); got[len(got)-1] != "" {
		t.Errorf("a credential for another port was sent: %q", got[len(got)-1])
	}

	// Without a readable local credential the command stops before it calls the host.
	hostDataDir(t, 0)
	n := len(api.sent())
	r := runHost(t, srv.URL, "", nil, "token", "ls")
	if r.code != ExitError || !strings.Contains(r.stderr, "cannot read the local credential of the host") || !strings.Contains(r.stderr, "sudo -u") {
		t.Errorf("no credential: %d %s", r.code, r.stderr)
	}
	if len(api.sent()) != n {
		t.Error("the command called the host without a credential")
	}
}

// A 401 or 403 of a host command after FLATS_TOKEN names FLATS_TOKEN: the CLI sends the local credential only while
// the variable is unset (rule 71), so the host's advice to use the local credential needs that step. --json keeps the
// host's members and adds the line as "hint", unless the host sent a member "hint". After the local credential the
// answer is the host's alone.
func TestHostCommandRefusalNamesFlatsToken(t *testing.T) {
	const hint = "flats sent FLATS_TOKEN, and a client token never opens a host command. Unset FLATS_TOKEN, then run the command again on the host"
	for _, c := range []struct {
		status            int
		category, message string
	}{
		{http.StatusUnauthorized, "unauthenticated", "the credential of the request is not valid"},
		{http.StatusForbidden, "forbidden", "a client token never calls a host command"},
	} {
		body := `{"category": "` + c.category + `", "error": "` + c.message + `"}`
		_, srv := newHostAPI(t, jsonReply(c.status, body))
		hostDataDir(t, portOf(t, srv.URL))
		token := map[string]string{"FLATS_TOKEN": "flats_tk_x"}
		if r := runHost(t, srv.URL, "", token, "token", "ls"); r.code != ExitError || !strings.Contains(r.stderr, c.message) || !strings.Contains(r.stderr, hint) {
			t.Errorf("%d with FLATS_TOKEN: %d %s", c.status, r.code, r.stderr)
		}
		r := runHost(t, srv.URL, "", token, "token", "ls", "--json")
		var got map[string]string
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || r.code != ExitError || got["category"] != c.category || got["error"] != c.message || got["hint"] != hint {
			t.Errorf("--json %d with FLATS_TOKEN: %d %q, %v", c.status, r.code, r.stdout, err)
		}
		if r := runHost(t, srv.URL, "", nil, "token", "ls"); r.code != ExitError || strings.Contains(r.stderr, "FLATS_TOKEN") {
			t.Errorf("%d with the local credential: %d %s", c.status, r.code, r.stderr)
		}
		if r := runHost(t, srv.URL, "", nil, "token", "ls", "--json"); r.code != ExitError || r.stdout != body+"\n" {
			t.Errorf("--json %d with the local credential: %d %q", c.status, r.code, r.stdout)
		}
	}

	body := `{"category": "forbidden", "error": "a client token never calls a host command", "hint": "the host's own advice"}`
	_, srv := newHostAPI(t, jsonReply(http.StatusForbidden, body))
	hostDataDir(t, portOf(t, srv.URL))
	r := runHost(t, srv.URL, "", map[string]string{"FLATS_TOKEN": "flats_tk_x"}, "token", "ls", "--json")
	if r.code != ExitError || r.stdout != body+"\n" {
		t.Errorf("--json with the host's own hint: %d %q", r.code, r.stdout)
	}

	// A body that is not a JSON object, as a proxy may send, keeps its bytes under --json.
	for _, c := range []struct {
		status int
		body   string
	}{{http.StatusUnauthorized, "null"}, {http.StatusForbidden, "the proxy refused the request\n"}} {
		_, srv := newHostAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		})
		hostDataDir(t, portOf(t, srv.URL))
		r := runHost(t, srv.URL, "", map[string]string{"FLATS_TOKEN": "flats_tk_x"}, "token", "ls", "--json")
		if r.code != ExitError || r.stdout != strings.TrimSuffix(c.body, "\n")+"\n" {
			t.Errorf("--json %d with the body %q: %d %q", c.status, c.body, r.code, r.stdout)
		}
	}
}

// secret set finds the local credential before it reads the secret, so that a user who cannot read the data directory
// is refused before typing it.
func TestSecretSetFindsTheCredentialFirst(t *testing.T) {
	api, srv := newHostAPI(t, jsonReply(200, `{"status": "done", "message": "stored"}`))
	hostDataDir(t, 0)
	const secret = "s3cret\n"
	stdin := strings.NewReader(secret)
	r := runHostIn(t, srv.URL, stdin, nil, "auth", "oidc", "secret", "set", "--issuer", "https://id.example.test", "--client-id", "flats")
	if r.code != ExitError || !strings.Contains(r.stderr, "cannot read the local credential of the host") {
		t.Fatalf("no credential: %d %s", r.code, r.stderr)
	}
	if read := len(secret) - stdin.Len(); read != 0 || len(api.sent()) != 0 {
		t.Errorf("the command read %d bytes of the secret and made %d calls", read, len(api.sent()))
	}
}

func TestHostCommandRedirects(t *testing.T) {
	other, otherSrv := newHostAPI(t, jsonReply(200, `{"tokens": []}`))
	var api *hostAPI
	api, srv := newHostAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("hop") {
		case "":
			http.Redirect(w, r, "/api/tokens?hop=same", http.StatusTemporaryRedirect)
		case "same":
			// Another port of the same loopback address is another origin.
			http.Redirect(w, r, otherSrv.URL+"/api/tokens?hop=other", http.StatusTemporaryRedirect)
		}
	})
	_, value := hostDataDir(t, portOf(t, srv.URL))
	if r := runHost(t, srv.URL, "", nil, "token", "ls"); r.code != 0 {
		t.Fatalf("ls: %d %s", r.code, r.stderr)
	}
	if got := api.sent(); len(got) != 2 || got[0] != "Bearer "+value || got[1] != "Bearer "+value {
		t.Errorf("same origin: sent %q", got)
	}
	if got := other.sent(); len(got) != 1 || got[0] != "" {
		t.Errorf("another origin: sent %q", got)
	}
}

// An origin is the scheme, the host and the port, a missing port being the default port of the scheme (rule 71).
func TestOrigin(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"http://LocalHost/api/auth", "http://localhost:80/api/tokens", true},
		{"https://flats.example.test/", "https://flats.example.test:443/api", true},
		{"http://flats.example.test:443", "https://flats.example.test", false},
		{"http://127.0.0.1:7878", "http://127.0.0.1:7879", false},
		{"http://127.0.0.1:7878", "http://localhost:7878", false},
	} {
		a, _ := url.Parse(c.a)
		b, _ := url.Parse(c.b)
		if got := origin(a) == origin(b); got != c.same {
			t.Errorf("%s and %s: same origin %v, want %v", c.a, c.b, got, c.same)
		}
	}
}

func TestTokenCreatePrintsTheValueOnce(t *testing.T) {
	const value = "flats_tk_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	api, srv := newHostAPI(t, jsonReply(201, `{"name": "ci", "scope": "agent", "created_at": "2026-12-09T00:00:00Z",
		"created_by": "cli", "expires_at": null, "expired": false, "last_used_at": null, "value": "`+value+`"}`))
	hostDataDir(t, portOf(t, srv.URL))
	r := runHost(t, srv.URL, "", nil, "token", "create", "ci", "--scope", "agent", "--expires", "90d")
	if r.code != 0 || r.stdout != value+"\n" {
		t.Fatalf("create: %d stdout %q stderr %s", r.code, r.stdout, r.stderr)
	}
	if strings.Contains(r.stderr, value) || !strings.Contains(r.stderr, "no command shows it again") || !strings.Contains(r.stderr, core.NotUsedYet) {
		t.Errorf("stderr: %s", r.stderr)
	}
	var body map[string]string
	if err := json.Unmarshal(api.bodys[0], &body); err != nil || body["name"] != "ci" || body["scope"] != "agent" || body["expires"] != "90d" {
		t.Errorf("body %s: %v", api.bodys[0], err)
	}
}

func TestHostCommandAnswers(t *testing.T) {
	const status = `{"oidc": {"issuer": "https://id.example.test", "client_id": "flats", "allow": ["a@example.test", "sub:42"], "seq": 3,
		"client_secret": {"issuer": "https://id.example.test", "client_id": "flats", "stored": false}, "last_check": null},
		"loopback": "open", "sessions": 0, "tokens": 2}`
	_, srv := newHostAPI(t, jsonReply(200, status))
	hostDataDir(t, portOf(t, srv.URL))
	r := runHost(t, srv.URL, "", nil, "auth", "status")
	for _, want := range []string{"sequence 3", "allowlist (2)", "sub:42", "client secret: gone", "not yet checked", "Client tokens: 2", core.NotUsedYet} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("status lacks %q:\n%s", want, r.stdout)
		}
	}

	// A stored client secret with the time that the host sends, and from a host that sends none. The test formats the
	// time in the zone of the machine, as the CLI does, so the expected line holds in every zone.
	setAt := time.Date(2026, 12, 9, 8, 7, 0, 0, time.UTC)
	for _, c := range []struct{ name, updated, set string }{
		{"with its time", `, "updated_at": "` + setAt.Format(time.RFC3339) + `"`, ", set " + setAt.Local().Format(timeFmt)},
		{"without a time", "", ""},
	} {
		body := `{"oidc": {"issuer": "https://id.example.test", "client_id": "flats", "allow": ["a@example.test"], "seq": 1,
		"client_secret": {"issuer": "https://id.example.test", "client_id": "flats", "stored": true` + c.updated + `},
		"last_check": null}, "loopback": "open", "sessions": 0, "tokens": 0}`
		_, srv := newHostAPI(t, jsonReply(200, body))
		hostDataDir(t, portOf(t, srv.URL))
		want := "client secret: stored" + c.set + ", for issuer https://id.example.test and client ID flats\n"
		if r := runHost(t, srv.URL, "", nil, "auth", "status"); r.code != 0 || !strings.Contains(r.stdout, want) {
			t.Errorf("a stored secret %s: %d %s %s", c.name, r.code, r.stdout, r.stderr)
		}
	}

	// An older host answers an unknown route with text.
	_, old := newHostAPI(t, func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })
	hostDataDir(t, portOf(t, old.URL))
	if r := runHost(t, old.URL, "", nil, "token", "revoke", "ci"); r.code != ExitError || !strings.Contains(r.stderr, "older than this command") {
		t.Errorf("older host: %d %s", r.code, r.stderr)
	}
}
