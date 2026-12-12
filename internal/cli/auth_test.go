package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/core"
)

// hostAPI is a host that records the method and path, the Authorization header and the body of each request.
type hostAPI struct {
	mu    sync.Mutex
	calls []string
	auths []string
	bodys [][]byte
	reply http.HandlerFunc
}

func newHostAPI(t *testing.T, reply http.HandlerFunc) (*hostAPI, *httptest.Server) {
	h := &hostAPI{reply: reply}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.calls = append(h.calls, r.Method+" "+r.URL.RequestURI())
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

// requests returns the method and path of each request, each followed by its JSON body with sorted members, if it has
// one.
func (h *hostAPI) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for i, call := range h.calls {
		if len(h.bodys[i]) == 0 {
			out = append(out, call)
			continue
		}
		var v any
		if err := json.Unmarshal(h.bodys[i], &v); err != nil {
			out = append(out, call+" (not JSON) "+string(h.bodys[i]))
			continue
		}
		b, _ := json.Marshal(v)
		out = append(out, call+" "+string(b))
	}
	return out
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
	return runHostWith(t, hostURL, stdin, nil, vars, args...)
}

// runHostWith is runHostIn with the HTTP client hc; nil is the client of the CLI.
func runHostWith(t *testing.T, hostURL string, stdin io.Reader, hc *http.Client, vars map[string]string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	env := Env{Stdin: stdin, Stdout: &out, Stderr: &errb, Home: t.TempDir(), ConfigDir: t.TempDir(),
		Launchd: (&fakeLaunchctl{}).run, HTTP: hc}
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
			!strings.Contains(r.stdout, core.NotRequiredYet) {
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

// A redirect to another scheme or to another host carries no Authorization (rule 71). The Go client keeps the header on
// another scheme of the same host and on a subdomain, so there only the check of the command drops it. The client of
// the test dials the two test servers whatever host a URL names: plain HTTP to one and TLS to the other.
func TestHostCommandRedirectsToAnotherSchemeOrHost(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	record := func(r *http.Request) {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		mu.Lock()
		seen = append(seen, scheme+"://"+r.Host+" "+r.Header.Get("Authorization"))
		mu.Unlock()
	}
	tokens := jsonReply(200, `{"tokens": []}`)
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { record(r); tokens(w, r) }))
	t.Cleanup(tlsSrv.Close)
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		switch r.Host {
		case "flats.example.test:7443":
			http.Redirect(w, r, "https://flats.example.test:7443/api/tokens", http.StatusTemporaryRedirect)
		case "example.test:7443":
			http.Redirect(w, r, "http://api.example.test:7443/api/tokens", http.StatusTemporaryRedirect)
		default:
			tokens(w, r)
		}
	}))
	t.Cleanup(plainSrv.Close)
	conf := tlsSrv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	conf.ServerName = "example.com" // a name of the certificate of httptest
	var dialer net.Dialer
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, plainSrv.Listener.Addr().String())
		},
		DialTLSContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&tls.Dialer{NetDialer: &dialer, Config: conf}).DialContext(ctx, network, tlsSrv.Listener.Addr().String())
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	token := map[string]string{"FLATS_TOKEN": "flats_tk_x"}
	for _, c := range []struct{ what, from, to string }{
		{"another scheme", "http://flats.example.test:7443", "https://flats.example.test:7443"},
		{"another host", "http://example.test:7443", "http://api.example.test:7443"},
	} {
		mu.Lock()
		seen = nil
		mu.Unlock()
		r := runHostWith(t, c.from, strings.NewReader(""), &http.Client{Transport: tr}, token, "token", "ls")
		mu.Lock()
		got := append([]string(nil), seen...)
		mu.Unlock()
		want := []string{c.from + " Bearer flats_tk_x", c.to + " "}
		if r.code != 0 || strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: exit %d, sent %q, want %q; %s", c.what, r.code, got, want, r.stderr)
		}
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
	if strings.Contains(r.stderr, value) || !strings.Contains(r.stderr, "no command shows it again") || !strings.Contains(r.stderr, core.NotRequiredYet) {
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
	for _, want := range []string{"sequence 3", "allowlist (2)", "sub:42", "client secret: gone", "not yet checked", "Client tokens: 2", core.NotRequiredYet} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("status lacks %q:\n%s", want, r.stdout)
		}
	}

	// A stored client secret from a host that sends no time for it. TestHostCommandTimesInAFixedZone checks the line
	// with the time.
	const noTime = `{"oidc": {"issuer": "https://id.example.test", "client_id": "flats", "allow": ["a@example.test"], "seq": 1,
		"client_secret": {"issuer": "https://id.example.test", "client_id": "flats", "stored": true}, "last_check": null},
		"loopback": "open", "sessions": 0, "tokens": 0}`
	_, bare := newHostAPI(t, jsonReply(200, noTime))
	hostDataDir(t, portOf(t, bare.URL))
	if r := runHost(t, bare.URL, "", nil, "auth", "status"); r.code != 0 ||
		!strings.Contains(r.stdout, "client secret: stored, for issuer https://id.example.test and client ID flats\n") {
		t.Errorf("a stored secret without a time: %d %s %s", r.code, r.stdout, r.stderr)
	}

	// An older host answers an unknown route with text.
	_, old := newHostAPI(t, func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })
	hostDataDir(t, portOf(t, old.URL))
	if r := runHost(t, old.URL, "", nil, "token", "revoke", "ci"); r.code != ExitError || !strings.Contains(r.stderr, "older than this command") {
		t.Errorf("older host: %d %s", r.code, r.stderr)
	}
}

// Each host command sends its method, path and JSON body; auth status and token create print the host's JSON with
// --json; token ls marks an expired token (rules 16 and 38).
func TestHostCommandRequests(t *testing.T) {
	const status = `{"oidc": null, "loopback": "open", "sessions": 0, "tokens": 0}`
	const created = `{"name": "ci.bot", "scope": "read", "created_at": "2026-12-09T10:00:00Z", "created_by": "cli",
		"expires_at": "2027-03-09T10:00:00Z", "expired": false, "last_used_at": null, "value": "flats_tk_AAAA"}`
	const list = `{"tokens": [
		{"name": "live", "scope": "agent", "created_at": "2026-12-01T10:00:00Z", "created_by": "cli", "expires_at": "2027-12-01T10:00:00Z", "expired": false, "last_used_at": null},
		{"name": "old", "scope": "read", "created_at": "2026-11-01T10:00:00Z", "created_by": "cli", "expires_at": "2026-11-02T10:00:00Z", "expired": true, "last_used_at": null}]}`
	done := jsonReply(200, `{"status": "done", "message": "done"}`)
	api, srv := newHostAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/auth":
			jsonReply(200, status)(w, r)
		case "POST /api/tokens":
			jsonReply(201, created)(w, r)
		case "GET /api/tokens":
			jsonReply(200, list)(w, r)
		case "PUT /api/auth/oidc", "PATCH /api/auth/oidc", "DELETE /api/auth/oidc", "PUT /api/auth/oidc/secret",
			"DELETE /api/auth/oidc/secret", "DELETE /api/tokens/ci.bot":
			done(w, r)
		default:
			jsonReply(404, `{"category": "not_found", "error": "no such route"}`)(w, r)
		}
	})
	hostDataDir(t, portOf(t, srv.URL))
	for _, c := range []struct {
		what, stdin string
		args        []string
		want        string
	}{
		{"oidc set", "", []string{"auth", "oidc", "set", "--issuer", "https://id.example.test", "--client-id", "flats", "--allow", "a@example.test", "--allow", "sub:42"},
			`PUT /api/auth/oidc {"allow":["a@example.test","sub:42"],"client_id":"flats","issuer":"https://id.example.test"}`},
		{"allow add", "", []string{"auth", "oidc", "allow", "add", "b@example.test", "c@example.test"},
			`PATCH /api/auth/oidc {"add":["b@example.test","c@example.test"]}`},
		{"allow rm", "", []string{"auth", "oidc", "allow", "rm", "a@example.test"}, `PATCH /api/auth/oidc {"remove":["a@example.test"]}`},
		{"secret set", "s3cret\n", []string{"auth", "oidc", "secret", "set", "--issuer", "https://id.example.test", "--client-id", "flats"},
			`PUT /api/auth/oidc/secret {"client_id":"flats","issuer":"https://id.example.test","value":"s3cret"}`},
		{"secret rm", "", []string{"auth", "oidc", "secret", "rm"}, `DELETE /api/auth/oidc/secret`},
		{"oidc off", "", []string{"auth", "oidc", "off"}, `DELETE /api/auth/oidc`},
		{"token create", "", []string{"token", "create", "ci.bot", "--scope", "read", "--expires", "90d"},
			`POST /api/tokens {"expires":"90d","name":"ci.bot","scope":"read"}`},
		{"token revoke", "", []string{"token", "revoke", "ci.bot"}, `DELETE /api/tokens/ci.bot`},
		{"token ls", "", []string{"token", "ls"}, `GET /api/tokens`},
		{"auth status", "", []string{"auth", "status"}, `GET /api/auth`},
	} {
		before := len(api.requests())
		r := runHost(t, srv.URL, c.stdin, nil, c.args...)
		got := api.requests()[before:]
		if r.code != 0 || len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: exit %d, sent %s, want %s; %s", c.what, r.code, strings.Join(got, " | "), c.want, r.stderr)
		}
		if c.what == "token ls" {
			for _, line := range strings.Split(r.stdout, "\n") {
				if strings.HasPrefix(line, "old ") && !strings.Contains(line, "(expired)") {
					t.Errorf("token ls does not mark the expired token: %q", line)
				}
				if strings.HasPrefix(line, "live ") && strings.Contains(line, "(expired)") {
					t.Errorf("token ls marks a token that has not expired: %q", line)
				}
			}
		}
	}
	if r := runHost(t, srv.URL, "", nil, "auth", "status", "--json"); r.code != 0 || r.stdout != status+"\n" {
		t.Errorf("auth status --json: exit %d, %q", r.code, r.stdout)
	}
	if r := runHost(t, srv.URL, "", nil, "token", "create", "ci.bot", "--scope", "read", "--json"); r.code != 0 || r.stdout != created+"\n" {
		t.Errorf("token create --json: exit %d, %q", r.code, r.stdout)
	}
}

// zoneTest is set in the environment of the process of its own that TestHostCommandTimesInAFixedZone starts.
const zoneTest = "FLATS_CLI_TEST_ZONE"

// The CLI prints each time of a host command in the local zone, as "2006-01-02 15:04". The test runs again in a
// process of its own, where no other test reads time.Local. There it sets the local zone to +05:30 and expects each
// time written out, so another layout or another zone fails whatever the zone of the machine.
func TestHostCommandTimesInAFixedZone(t *testing.T) {
	if os.Getenv(zoneTest) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHostCommandTimesInAFixedZone$", "-test.count=1", "-test.v", "-test.timeout=120s")
		cmd.Env = append(os.Environ(), zoneTest+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestHostCommandTimesInAFixedZone") {
			t.Fatalf("the test in the zone +05:30, in a process of its own: %v\n%s", err, out)
		}
		return
	}
	time.Local = time.FixedZone("+0530", 5*60*60+30*60)

	const status = `{"oidc": {"issuer": "https://id.example.test", "client_id": "flats", "allow": ["a@example.test"], "seq": 1,
		"client_secret": {"issuer": "https://id.example.test", "client_id": "flats", "stored": true, "updated_at": "2026-12-09T08:07:00Z"},
		"last_check": null}, "loopback": "open", "sessions": 0, "tokens": 1}`
	const created = `{"name": "ci", "scope": "agent", "created_at": "2026-12-09T10:00:00Z", "created_by": "cli",
		"expires_at": "2026-12-09T11:00:00Z", "expired": false, "last_used_at": null, "value": "flats_tk_AAAA"}`
	const list = `{"tokens": [{"name": "old", "scope": "agent", "created_at": "2026-12-01T18:45:00Z", "created_by": "cli",
		"expires_at": "2026-12-09T11:00:00Z", "expired": true, "last_used_at": "2026-12-08T23:59:00Z"}]}`
	_, srv := newHostAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/auth":
			jsonReply(200, status)(w, r)
		case "POST /api/tokens":
			jsonReply(201, created)(w, r)
		default:
			jsonReply(200, list)(w, r)
		}
	})
	hostDataDir(t, portOf(t, srv.URL))
	const secret = "  client secret: stored, set 2026-12-09 13:37, for issuer https://id.example.test and client ID flats\n"
	if r := runHost(t, srv.URL, "", nil, "auth", "status"); r.code != 0 || !strings.Contains(r.stdout, secret) {
		t.Errorf("auth status: exit %d, want the line %q in\n%s", r.code, secret, r.stdout)
	}
	if r := runHost(t, srv.URL, "", nil, "token", "create", "ci", "--scope", "agent", "--expires", "1h"); r.code != 0 ||
		!strings.Contains(r.stderr, "; it expires 2026-12-09 16:30.") {
		t.Errorf("token create: exit %d, want \"it expires 2026-12-09 16:30\" in\n%s", r.code, r.stderr)
	}
	const row = "old agent 2026-12-02 00:15 2026-12-09 16:30 (expired) 2026-12-09 05:29"
	r := runHost(t, srv.URL, "", nil, "token", "ls")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if r.code != 0 || len(lines) != 2 || strings.Join(strings.Fields(lines[1]), " ") != row {
		t.Errorf("token ls: exit %d, want the row %q in\n%s", r.code, row, r.stdout)
	}
}
