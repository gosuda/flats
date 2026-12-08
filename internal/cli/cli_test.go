package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	flatsapp "github.com/gosuda/flats/internal/app"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/filelock"
	"github.com/gosuda/flats/internal/launchd"
	"github.com/gosuda/flats/internal/ostest"
	"github.com/gosuda/flats/internal/store"
)

// fakeAPI serves canned replies keyed by "METHOD /path" and records requests.
type fakeAPI struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]func(w http.ResponseWriter, r *http.Request, body []byte)
	reqs   []recorded
}

type recorded struct {
	method, path, query, client string
	body                        []byte
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{t: t, routes: map[string]func(http.ResponseWriter, *http.Request, []byte){}}
	f.handle("GET /api/status", 200, `{"ok": true, "system": {"tailnet": "example.ts.net"}, "upload_max_bytes": 20000000}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, recorded{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Flats-Client"), body})
		h := f.routes[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if h == nil {
			w.WriteHeader(404)
			io.WriteString(w, `{"error": "not found"}`)
			return
		}
		h(w, r, body)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) handle(route string, code int, body string) {
	f.routes[route] = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

func (f *fakeAPI) last(route string) recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].method+" "+f.reqs[i].path == route {
			return f.reqs[i]
		}
	}
	f.t.Fatalf("no request for %s", route)
	return recorded{}
}

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, srvURL string, stdin string, args ...string) result {
	t.Helper()
	return runEnv(t, Env{Stdin: strings.NewReader(stdin)}, srvURL, args...)
}

func runEnv(t *testing.T, env Env, srvURL string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	env.Stdout, env.Stderr = &out, &errb
	// Never reach the real launchd or the real ~/Library/LaunchAgents
	// (`status` queries launchd on macOS).
	if env.Launchd == nil {
		env.Launchd = (&fakeLaunchctl{}).run
	}
	if env.Home == "" {
		env.Home = t.TempDir()
	}
	// Never read or write the real saved connection.
	if env.ConfigDir == "" {
		env.ConfigDir = t.TempDir()
	}
	env.Getenv = func(k string) string {
		if k == "FLATS_URL" {
			return srvURL
		}
		return ""
	}
	code := Run(context.Background(), args, env)
	return result{code, out.String(), errb.String()}
}

func TestSaveDraftDoesNotCreateVersion(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/draft", 201, `{"draft":{"flat":"blog","revision":1,"hash":"abc","size":2048,"files":3,"kind":"static","git_sha":"0123456789abcdef","git_dirty":true}}`)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"index.html": "<h1>x</h1>", "css/site.css": "a{}", ".DS_Store": "x", "node_modules/m.js": "x"})
	r := run(t, srv.URL, "", "save-draft", "blog", dir, "--message", "first try")
	if r.code != ExitOK || !strings.Contains(r.stdout, "Private Draft revision 1") || !strings.Contains(r.stdout, "flats create-version blog --revision 1 --hash abc") {
		t.Fatalf("save: %+v", r)
	}
	request := api.last("POST /api/flats/blog/draft")
	if request.client != "cli" || strings.Contains(request.query, "deploy=") || !strings.Contains(request.query, "message=first+try") {
		t.Fatalf("request: %+v", request)
	}
	if names := keys(untar(t, request.body)); strings.Join(names, ",") != "css/site.css,index.html" {
		t.Fatal(names)
	}
	for _, request := range api.reqs {
		if request.method == "POST" && request.path != "/api/flats/blog/draft" {
			t.Fatalf("save crossed version boundary: %+v", request)
		}
	}
	if r := run(t, srv.URL, "", "deploy", dir, "--flat", "blog"); r.code != ExitUsage || !strings.Contains(r.stderr, "save-draft") {
		t.Fatalf("old directory deployment: %+v", r)
	}
}

func TestDeploySaveOnlyAndJSON(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/draft", 201, `{"draft":{"flat":"blog","revision":5,"hash":"saved-five","files":1,"size":3}}`)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"index.html": "hey"})

	r := run(t, srv.URL, "", "save-draft", "blog", dir)
	if r.code != 0 || !strings.Contains(r.stdout, "flats create-version blog --revision 5 --hash saved-five") {
		t.Fatalf("exit %d: %s %s", r.code, r.stdout, r.stderr)
	}
	if q := api.last("POST /api/flats/blog/draft").query; strings.Contains(q, "deploy") {
		t.Errorf("save-only query = %q", q)
	}

	r = run(t, srv.URL, "", "--json", "save-draft", "blog", dir)
	var v map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &v) != nil || v["draft"] == nil || v["version"] != nil {
		t.Fatalf("json mode: exit %d stdout %q", r.code, r.stdout)
	}
}

func TestDeployValidationFailure(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/draft", 422, `{
  "error": "upload rejected:\n- flats.json: unknown field \"knd\" (fix: use kind)\n- index.html is missing (fix: add index.html)",
  "problems": [
    {"path": "flats.json", "message": "unknown field \"knd\"", "fix": "use kind"},
    {"message": "index.html is missing", "fix": "add index.html at the bundle root"}
  ]
}`)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"flats.json": `{"knd":"static"}`})
	r := run(t, srv.URL, "", "save-draft", "blog", dir)
	if r.code != ExitError {
		t.Fatalf("exit %d", r.code)
	}
	for _, want := range []string{
		"error: upload rejected:\n",
		"  - flats.json: unknown field \"knd\"\n    fix: use kind\n",
		"  - index.html is missing\n    fix: add index.html at the bundle root\n",
	} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, r.stderr)
		}
	}
	// The problems are printed once, structured, not again from the message.
	if strings.Count(r.stderr, "use kind") != 1 {
		t.Errorf("problems repeated:\n%s", r.stderr)
	}

	r = run(t, srv.URL, "", "save-draft", "blog", dir, "--json")
	if r.code != ExitError || !strings.Contains(r.stdout, `"problems"`) {
		t.Fatalf("json: exit %d stdout %s", r.code, r.stdout)
	}
}

func TestDeployHealthFailure(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/deploy", 422, `{"error":"deploy of version 7 failed its health check (the previous live version keeps serving)","health":{"path":"/healthz","status":500,"ok":false,"millis":4,"body_head":"boom\n trace"}}`)
	r := run(t, srv.URL, "", "deploy", "--flat", "blog", "--version", "7")
	if r.code != ExitError {
		t.Fatalf("exit %d", r.code)
	}
	for _, want := range []string{"previous live version keeps serving", "GET /healthz -> 500 in 4ms (failed)", "response body: boom trace"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("missing %q: %s", want, r.stderr)
		}
	}
}

func TestDeployExistingVersion(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/deploy", 200, `{"flat": {"slug": "blog", "private_url": "https://blog.ts"}, "version": 2, "previous": 1, "health": {"path": "/", "status": 200, "ok": true}}`)
	r := run(t, srv.URL, "", "deploy", "--flat", "blog", "--version", "2")
	if r.code != 0 || !strings.Contains(r.stdout, "Version 2 is live (was 1).") {
		t.Fatalf("exit %d: %s %s", r.code, r.stdout, r.stderr)
	}
	if b := string(api.last("POST /api/flats/blog/deploy").body); b != `{"version":2}` {
		t.Errorf("body = %s", b)
	}
}

func TestUsageErrors(t *testing.T) {
	_, srv := newFakeAPI(t)
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"deploy", "./dist"},
		{"deploy", "--flat", "x"},
		{"deploy", "--flat", "x", "--version", "2", "--message", "ignored"},
		{"visibility", "blog", "everyone"},
		{"info"},
		{"info", "a", "b"},
		{"list", "--nope"},
		{"secret"},
		{"secret", "show", "blog"},
	} {
		if r := run(t, srv.URL, "", args...); r.code != ExitUsage {
			t.Errorf("%v: exit %d, stderr %s", args, r.code, r.stderr)
		}
	}
	if r := run(t, srv.URL, "", "help", "deploy"); r.code != 0 || !strings.Contains(r.stdout, "usage: flats deploy") {
		t.Errorf("help: %d %s", r.code, r.stdout)
	}
	if r := run(t, srv.URL, "", "rollback", "-h"); r.code != 0 || !strings.Contains(r.stdout, "-to") {
		t.Errorf("-h: %d %s", r.code, r.stdout)
	}
}

func TestVisibilityPendingApproval(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/visibility", 202, `{
  "status": "pending_approval",
  "approval": {"id": "apr-1", "flat": "blog", "action": "set_visibility", "status": "pending"},
  "approval_url": "https://flats.tail.ts.net/approvals/apr-1",
  "message": "This action needs the operator's approval."
}`)
	r := run(t, srv.URL, "", "visibility", "blog", "public-unlisted", "--reason", "share with a friend")
	if r.code != ExitPending {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "Approval needed: https://flats.tail.ts.net/approvals/apr-1") {
		t.Errorf("stdout: %s", r.stdout)
	}
	if !strings.Contains(r.stdout, pendingPublicNotice+"\n") || strings.Contains(r.stdout, "This flat is public:") {
		t.Errorf("pending Public notice is not future tense:\n%s", r.stdout)
	}
	var body map[string]string
	_ = json.Unmarshal(api.last("POST /api/flats/blog/visibility").body, &body)
	if body["visibility"] != "public-unlisted" || body["reason"] != "share with a friend" {
		t.Errorf("body = %v", body)
	}

	r = run(t, srv.URL, "", "--json", "visibility", "blog", "public-unlisted")
	if r.code != ExitPending || !strings.Contains(r.stdout, `"approval_url"`) ||
		!strings.Contains(r.stdout, pendingPublicNotice) || strings.Contains(r.stdout, "This flat is public:") {
		t.Errorf("json: %d %s", r.code, r.stdout)
	}
}

func TestVisibilityApplied(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/visibility", 200, `{"status": "done", "flat": {"slug": "blog", "visibility": "private"}, "message": "visibility changed to private"}`)
	r := run(t, srv.URL, "", "visibility", "blog", "private")
	if r.code != 0 || !strings.Contains(r.stdout, "blog is private") || strings.Contains(r.stdout, "NOT access control") {
		t.Fatalf("exit %d: %s", r.code, r.stdout)
	}
}

func TestDeletePending(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("DELETE /api/flats/blog", 202, `{"status": "pending_approval", "approval_url": "http://c/approvals/apr-2", "message": "needs approval"}`)
	r := run(t, srv.URL, "", "delete", "blog", "--reason", "old")
	if r.code != ExitPending || !strings.Contains(r.stdout, "http://c/approvals/apr-2") {
		t.Fatalf("exit %d: %s", r.code, r.stdout)
	}
	if q := api.last("DELETE /api/flats/blog").query; q != "reason=old" {
		t.Errorf("query = %q", q)
	}
}

func TestDeletePrintsCleanupPendingFromStatusOnly(t *testing.T) {
	api, srv := newFakeAPI(t)
	// Hosts older than #112 report cleanup pending only through the status
	// string, without the result_data bool.
	api.handle("DELETE /api/flats/blog", 200, `{"status": "cleanup_pending", "message": "deletion applied"}`)
	r := run(t, srv.URL, "", "delete", "blog")
	if r.code != 0 || !strings.Contains(r.stdout, "Status: cleanup_pending") {
		t.Fatalf("exit %d: %s", r.code, r.stdout)
	}
}

func TestSecretSetNeverPrintsValue(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("PUT /api/flats/blog/secrets/API_TOKEN", 200, `{"name": "API_TOKEN", "status": "stored; redeploy to apply"}`)
	const value = "s3cr3t-value"
	r := run(t, srv.URL, value+"\n", "secret", "set", "blog", "API_TOKEN")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, value) {
		t.Fatal("secret value was printed")
	}
	var body map[string]string
	_ = json.Unmarshal(api.last("PUT /api/flats/blog/secrets/API_TOKEN").body, &body)
	if body["value"] != value {
		t.Fatalf("sent %q (trailing newline must be trimmed)", body["value"])
	}
	if r := run(t, srv.URL, "", "secret", "set", "blog", "API_TOKEN"); r.code != ExitError {
		t.Errorf("empty stdin: exit %d", r.code)
	}

	api.handle("GET /api/flats/blog/secrets", 200, `{"secrets": [{"name": "API_TOKEN", "updated_at": "2026-10-01T00:00:00Z"}]}`)
	if r := run(t, srv.URL, "", "secret", "ls", "blog"); r.code != 0 || !strings.Contains(r.stdout, "API_TOKEN") {
		t.Errorf("ls: %d %s", r.code, r.stdout)
	}
	api.handle("DELETE /api/flats/blog/secrets/API_TOKEN", 403, `{"error": "secret values are set by the operator"}`)
	if r := run(t, srv.URL, "", "secret", "rm", "blog", "API_TOKEN"); r.code != ExitError || !strings.Contains(r.stderr, "set by the operator") {
		t.Errorf("rm: %d %s", r.code, r.stderr)
	}
}

func TestRollbackAndPreview(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/blog/rollback", 200, `{"flat": {"slug": "blog"}, "version": 2, "previous": 4, "health": {"path": "/", "status": 200, "ok": true}}`)
	if r := run(t, srv.URL, "", "rollback", "blog", "--to", "2"); r.code != 0 || !strings.Contains(r.stdout, "Version 2 is live (was 4).") {
		t.Fatalf("rollback: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if b := string(api.last("POST /api/flats/blog/rollback").body); b != `{"restore_data":false,"version":2}` {
		t.Errorf("rollback body = %s", b)
	}
	if run(t, srv.URL, "", "rollback", "blog"); string(api.last("POST /api/flats/blog/rollback").body) != `{"restore_data":false,"version":0}` {
		t.Errorf("default rollback body = %s", api.last("POST /api/flats/blog/rollback").body)
	}

	if run(t, srv.URL, "", "rollback", "blog", "--restore-data"); string(api.last("POST /api/flats/blog/rollback").body) != `{"restore_data":true,"version":0}` {
		t.Errorf("restore-data rollback body = %s", api.last("POST /api/flats/blog/rollback").body)
	}

	api.handle("GET /api/flats/blog/versions", 200, `{"versions": [{"number": 3}, {"number": 9}, {"number": 5}]}`)
	api.handle("POST /api/flats/blog/previews", 201, `{"host": "blog-ab12cd34", "version": 0, "target":"draft", "revision":3, "url": "https://blog-ab12cd34.tail.ts.net", "expires_at": "2026-10-04T10:00:00Z"}`)
	r := run(t, srv.URL, "", "preview", "blog")
	if r.code != 0 || !strings.Contains(r.stdout, "https://blog-ab12cd34.tail.ts.net") {
		t.Fatalf("preview: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if b := string(api.last("POST /api/flats/blog/previews").body); b != `{"version":0}` {
		t.Errorf("preview body = %s", b)
	}
}

func TestListInfoVersionsApprovals(t *testing.T) {
	api, srv := newFakeAPI(t)
	flat := `{"slug": "blog", "name": "Blog", "visibility": "private", "live_version": 2, "private_url": "https://blog.ts", "versions": 2, "disk_bytes": 1500,
	          "live": {"number": 2, "kind": "static", "files": 3, "size": 1200, "git_sha": "deadbeefcafe"}}`
	api.handle("GET /api/flats", 200, `{"flats": [`+flat+`]}`)
	api.handle("GET /api/flats/blog", 200, flat)
	api.handle("GET /api/flats/blog/versions", 200, `{"versions": [
	  {"number": 2, "kind": "static", "files": 3, "size": 1200, "git_sha": "deadbeefcafe", "message": "fix\nnav", "created_at": "2026-10-02T00:00:00Z"},
	  {"number": 1, "kind": "static", "files": 2, "size": 900, "pruned": true, "created_at": "2026-10-01T00:00:00Z"}]}`)
	api.handle("GET /api/approvals", 200, `{"approvals": [{"id": "apr-9", "flat": "blog", "action": "set_visibility", "params": {"visibility": "public-listed", "from": "private"}, "status": "pending", "via": "cli"}]}`)

	r := run(t, srv.URL, "", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "blog") || !strings.Contains(r.stdout, "v2") {
		t.Errorf("list: %s", r.stdout)
	}
	r = run(t, srv.URL, "", "info", "blog")
	if r.code != 0 || !strings.Contains(r.stdout, "version 2, static, type flat, 3 files, 1.2 kB, git deadbee") {
		t.Errorf("info: %s", r.stdout)
	}
	r = run(t, srv.URL, "", "versions", "blog")
	if r.code != 0 || !strings.Contains(r.stdout, "live") || !strings.Contains(r.stdout, "pruned") || !strings.Contains(r.stdout, "fix nav") {
		t.Errorf("versions: %s", r.stdout)
	}
	r = run(t, srv.URL, "", "approvals", "--status", "pending")
	if r.code != 0 || !strings.Contains(r.stdout, "set_visibility public-listed") {
		t.Errorf("approvals: %s", r.stdout)
	}
	if q := api.last("GET /api/approvals").query; q != "status=pending" {
		t.Errorf("approvals query = %q", q)
	}
	r = run(t, srv.URL, "", "info", "nope")
	if r.code != ExitError || !strings.Contains(r.stderr, "not found") {
		t.Errorf("missing flat: %d %s", r.code, r.stderr)
	}
}

func TestApprovalsWait(t *testing.T) {
	api, srv := newFakeAPI(t)
	var mu sync.Mutex
	counts := map[string]int{}
	// serveState registers the canned receipt sequence for one approval and
	// counts how often the CLI polled it.
	serveState := func(id string, queue ...string) {
		api.routes["GET /api/approvals/"+id] = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			mu.Lock()
			defer mu.Unlock()
			state := queue[0]
			if len(queue) > 1 {
				queue = queue[1:]
			}
			counts[id]++
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id": %q, "status": %q, "result": "version 2 is live", "result_data": {"version": 2}}`, id, state)
		}
	}
	polls := func(id string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[id]
	}
	wait := func(args ...string) result {
		return runEnv(t, Env{PollInterval: time.Millisecond}, srv.URL, args...)
	}

	serveState("apr-ok", "approved")
	r := wait("approvals", "wait", "apr-ok")
	if r.code != ExitOK || !strings.Contains(r.stdout, "Approval apr-ok approved: version 2 is live") || strings.Contains(r.stdout, "result_data") {
		t.Errorf("plain wait: %d %q %q", r.code, r.stdout, r.stderr)
	}
	if polls("apr-ok") != 1 {
		t.Errorf("a decided receipt should end the wait: %d polls", polls("apr-ok"))
	}
	r = wait("--json", "approvals", "wait", "apr-ok", "--timeout", "5")
	if r.code != ExitOK || !strings.Contains(r.stdout, `"status": "approved"`) || strings.Contains(r.stdout, "approved:") {
		t.Errorf("json wait: %d %q", r.code, r.stdout)
	}
	if p := api.last("GET /api/approvals/apr-ok").path; p != "/api/approvals/apr-ok" {
		t.Errorf("wait path = %q", p)
	}

	// A refused approval ends the wait without polling again.
	serveState("apr-no", "rejected")
	r = wait("approvals", "wait", "apr-no")
	if r.code != ExitError || !strings.Contains(r.stderr, "Approval apr-no ended rejected") || r.stdout != "" {
		t.Errorf("refused: %d %q %q", r.code, r.stdout, r.stderr)
	}
	if polls("apr-no") != 1 {
		t.Errorf("refusal should not be re-polled: %d", polls("apr-no"))
	}

	// Pending then approved polls until the decision lands.
	serveState("apr-later", "pending", "pending", "approved")
	r = wait("approvals", "wait", "apr-later")
	if r.code != ExitOK || !strings.Contains(r.stdout, "Approval apr-later approved") || polls("apr-later") != 3 {
		t.Errorf("pending then approved: %d %q %d", r.code, r.stdout, polls("apr-later"))
	}

	// An approval that leaves storage cleanup pending is not success.
	api.handle("GET /api/approvals/apr-mess", 200, `{"id": "apr-mess", "status": "approved", "result_data": {"cleanup_pending": true}}`)
	r = wait("approvals", "wait", "apr-mess")
	if r.code != ExitError || !strings.Contains(r.stderr, "Do not repeat deletion") || !strings.Contains(r.stderr, "apr-mess") || r.stdout != "" {
		t.Errorf("cleanup pending: %d %q %q", r.code, r.stdout, r.stderr)
	}

	// Unknown states and timeouts fail instead of waiting forever.
	serveState("apr-odd", "weird")
	r = wait("approvals", "wait", "apr-odd")
	if r.code != ExitError || !strings.Contains(r.stderr, "Unknown approval state") {
		t.Errorf("unknown state: %d %q %q", r.code, r.stdout, r.stderr)
	}
	serveState("apr-slow", "pending")
	start := time.Now()
	r = wait("approvals", "wait", "apr-slow", "--timeout", "1")
	if r.code != ExitError || !strings.Contains(r.stderr, "Timed out waiting for operator decision for apr-slow") {
		t.Errorf("timeout: %d %q %q", r.code, r.stdout, r.stderr)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("timeout waited %s", elapsed)
	}

	// Usage problems stay usage problems.
	if r := wait("approvals", "wait"); r.code != ExitUsage {
		t.Errorf("missing id: %d %q", r.code, r.stderr)
	}
	if r := wait("approvals", "wait", "apr-ok", "--timeout", "0"); r.code != ExitUsage {
		t.Errorf("bad timeout: %d %q", r.code, r.stderr)
	}
	api.handle("GET /api/approvals", 200, `{"approvals": []}`)
	if r := wait("approvals"); r.code != ExitOK || !strings.Contains(r.stdout, "No approval requests.") {
		t.Errorf("list routing broke: %d %q", r.code, r.stdout)
	}
}

func TestLogsFollow(t *testing.T) {
	api, srv := newFakeAPI(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var queries []string
	api.handle("GET /api/flats/blog", 200, `{"slug": "blog"}`)
	api.routes["GET /api/flats/blog/logs"] = func(w http.ResponseWriter, r *http.Request, _ []byte) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		n := len(queries)
		mu.Unlock()
		switch n {
		case 1:
			io.WriteString(w, `{"events": [{"id": 1, "time": "2026-10-03T00:00:00Z", "level": "info", "kind": "deploy", "message": "v1 live"}]}`)
		case 2:
			io.WriteString(w, `{"events": [{"id": 2, "time": "2026-10-03T00:00:01Z", "level": "warn", "kind": "deploy", "message": "v2 live"}]}`)
		default:
			cancel()
			io.WriteString(w, `{"events": []}`)
		}
	}
	var out, errb bytes.Buffer
	env := Env{Stdout: &out, Stderr: &errb, PollInterval: 5 * time.Millisecond,
		Getenv: func(k string) string {
			if k == "FLATS_URL" {
				return srv.URL
			}
			return ""
		}}
	code := Run(ctx, []string{"logs", "blog", "--follow", "--kind", "deploy"}, env)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "v1 live") || !strings.Contains(out.String(), "v2 live") {
		t.Errorf("out: %s", out.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(queries[0], "kind=deploy") || strings.Contains(queries[0], "after=") {
		t.Errorf("first query = %q", queries[0])
	}
	if !strings.Contains(queries[1], "after=1") || !strings.Contains(queries[2], "after=2") {
		t.Errorf("follow queries = %q", queries)
	}
}

func TestServeAndWorkerHooks(t *testing.T) {
	r := run(t, "", "", "serve")
	if r.code != ExitError || !strings.Contains(r.stderr, "serve is not wired yet") {
		t.Fatalf("unwired serve: %d %s", r.code, r.stderr)
	}
	var got []string
	Serve = func(args []string) error { got = args; return nil }
	Worker = func([]string) error { return errors.New("bad socket") }
	t.Cleanup(func() { Serve, Worker = nil, nil })
	if r := run(t, "", "", "serve", "--data", "/x"); r.code != 0 || strings.Join(got, " ") != "--data /x" {
		t.Fatalf("serve: %d %v", r.code, got)
	}
	if r := run(t, "", "", "worker"); r.code != ExitError || !strings.Contains(r.stderr, "bad socket") {
		t.Fatalf("worker: %d %s", r.code, r.stderr)
	}
}

type codedError struct{ code int }

func (e codedError) Error() string { return "fix config.json" }
func (e codedError) ExitCode() int { return e.code }

// Operator-action failures exit 78, so a service manager stops restarting.
func TestHooksMapExitCodes(t *testing.T) {
	Serve = func([]string) error { return errors.Join(errors.New("start"), codedError{ExitConfig}) }
	var got []string
	Config = func(_ context.Context, args []string, out io.Writer) error {
		got = args
		switch args[0] {
		case "bad":
			return codedError{ExitUsage}
		case "refuse":
			return codedError{ExitConfig}
		}
		io.WriteString(out, "shown\n")
		return nil
	}
	ConfigUsage = "config show [--config path]"
	t.Cleanup(func() { Serve, Config, ConfigUsage = nil, nil, "config <subcommand> [args]" })
	if r := run(t, "", "", "serve"); r.code != ExitConfig || !strings.Contains(r.stderr, "fix config.json") {
		t.Fatalf("serve: %d %s", r.code, r.stderr)
	}
	if r := run(t, "", "", "config", "show", "--config", "/c.json"); r.code != 0 || r.stdout != "shown\n" || strings.Join(got, " ") != "show --config /c.json" {
		t.Fatalf("config show: %d %q %v", r.code, r.stdout, got)
	}
	if r := run(t, "", "", "config", "refuse"); r.code != ExitConfig || !strings.Contains(r.stderr, "fix config.json") {
		t.Fatalf("config refusal: %d %s", r.code, r.stderr)
	}
	if r := run(t, "", "", "config", "bad"); r.code != ExitUsage || !strings.Contains(r.stderr, "usage: flats config show") {
		t.Fatalf("config usage: %d %s", r.code, r.stderr)
	}
	if r := run(t, "", "", "help", "config"); !strings.Contains(r.stdout, "usage: flats config show") {
		t.Fatalf("help config: %s", r.stdout)
	}
}

func TestUnreachableServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL
	srv.Close()
	r := run(t, u, "", "list")
	if r.code != ExitError || !strings.Contains(r.stderr, "cannot reach Flats at "+u) {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	// --url overrides FLATS_URL.
	_, live := newFakeAPI(t)
	if r := run(t, u, "", "status", "--url", live.URL); r.code != 0 || !strings.Contains(r.stdout, "running at "+live.URL) {
		t.Fatalf("--url: %d %s %s", r.code, r.stdout, r.stderr)
	}
}

func TestMCPConfig(t *testing.T) {
	r := run(t, "", "", "mcp-config", "--url", "http://127.0.0.1:7878/")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	for _, want := range []string{
		"claude mcp add --transport http flats http://127.0.0.1:7878/mcp",
		"[mcp_servers.flats]",
		"every version creation, deployment, rollback",
		"visibility change in both directions",
		"does not make a version live",
		`url = "http://127.0.0.1:7878/mcp"`,
		`"mcpServers"`,
		"agy mcp add flats http://127.0.0.1:7878/mcp",
		"~/.gemini/config/mcp_config.json",
		".agents/mcp_config.json",
		`"serverUrl": "http://127.0.0.1:7878/mcp"`,
		"flats_flats",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("missing %q:\n%s", want, r.stdout)
		}
	}
	r = run(t, "", "", "mcp-config", "--json")
	var v struct {
		URL    string `json:"url"`
		Cursor struct {
			JSON struct {
				MCPServers map[string]struct{ URL string } `json:"mcpServers"`
			} `json:"json"`
		} `json:"cursor"`
		Antigravity struct {
			Command string `json:"command"`
			File    string `json:"file"`
			JSON    struct {
				MCPServers map[string]struct {
					ServerURL string `json:"serverUrl"`
				} `json:"mcpServers"`
			} `json:"json"`
		} `json:"antigravity"`
	}
	wantAntigravityFile := "~/.gemini/config/mcp_config.json (global) or .agents/mcp_config.json (workspace)"
	if err := json.Unmarshal([]byte(r.stdout), &v); err != nil ||
		v.URL != DefaultURL+"/mcp" ||
		v.Cursor.JSON.MCPServers["flats"].URL != v.URL ||
		v.Antigravity.Command != "agy mcp add flats "+v.URL ||
		v.Antigravity.File != wantAntigravityFile ||
		v.Antigravity.JSON.MCPServers["flats"].ServerURL != v.URL {
		t.Fatalf("json: %v %+v\n%s", err, v, r.stdout)
	}
}

// fakeLaunchctl stands in for launchctl: bootstrap loads the job, bootout
// unloads it, and print fails while it is not loaded.
// fakeLaunchctl fakes launchctl and, for systemctl, the active state of
// the unit. onStop runs when a running service stops.
type fakeLaunchctl struct {
	mu     sync.Mutex
	calls  [][]string
	loaded bool
	active bool
	onStop func()
	// fail makes the next n calls whose first argument (or, for systemctl,
	// any argument) is the key fail.
	fail map[string]int
}

func (f *fakeLaunchctl) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	for key, n := range f.fail {
		if n > 0 && (args[0] == key || name == "systemctl" && slices.Contains(args, key)) {
			f.fail[key] = n - 1
			return []byte("injected failure"), errors.New("exit status 1")
		}
	}
	if name == "systemctl" {
		switch {
		case slices.Contains(args, "is-active"):
			if f.active {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), errors.New("exit status 3")
		case slices.Contains(args, "stop"):
			if f.active && f.onStop != nil {
				f.onStop()
			}
			f.active = false
		case slices.Contains(args, "start"), slices.Contains(args, "restart"):
			f.active = true
		}
		return nil, nil
	}
	switch args[0] {
	case "print":
		if !f.loaded {
			return []byte("Could not find service"), errors.New("exit status 113")
		}
		return []byte("gui/501/dev.flats.serve = {\n\tstate = running\n\tpid = 77\n}\n"), nil
	case "bootstrap", "load":
		f.loaded = true
	case "bootout":
		if !f.loaded {
			return nil, errors.New("exit status 3")
		}
		f.loaded = false
		if f.onStop != nil {
			f.onStop()
		}
	}
	return nil, nil
}

// holdLock takes the data lock of dir the way a running host does.
func holdLock(t *testing.T, dir string) *os.File {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "flats.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := filelock.TryLock(f); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// install.sh reinstalls without stopping the service. install stops it
// (keeping its definition) so the config can be prepared under the data
// lock, and starts the old definition again when that fails.
func TestInstallStopsRunningService(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", "")
			_, srv := newFakeAPI(t)
			home := t.TempDir()
			hermeticInstall(t, home)
			exe := filepath.Join(home, "flats")
			if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(home, "data")
			// A legacy host: an unbound database, run by the old service.
			for _, dir := range []string{data, filepath.Join(home, "other")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			st, err := store.Open(filepath.Join(data, "flats.db"))
			if err != nil {
				t.Fatal(err)
			}
			st.Close()
			definition := launchd.PlistPath(home)
			if goos == "linux" {
				definition = filepath.Join(home, ".config", "systemd", "user", "flats.service")
			}
			if err := os.MkdirAll(filepath.Dir(definition), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(definition, []byte("old serve --data "+data+" --permit portal"), 0o644); err != nil {
				t.Fatal(err)
			}
			lock := holdLock(t, data)
			fl := &fakeLaunchctl{loaded: true, active: true, onStop: func() { lock.Close() }}
			env := Env{Launchd: fl.run, Home: home, GOOS: goos, InstallWait: time.Second}
			running := func() bool { return fl.loaded && goos == "darwin" || fl.active && goos == "linux" }

			r := runEnv(t, env, srv.URL, "install", "--executable", exe, "--", "--permit", "portal")
			if r.code != 0 || !strings.Contains(r.stderr, "Stopped the running Flats service") {
				t.Fatalf("install: %+v", r)
			}
			raw, _ := os.ReadFile(definition)
			if !strings.Contains(string(raw), "--config") || !running() {
				t.Fatalf("new definition %q running=%t", raw, running())
			}
			if b, err := os.ReadFile(filepath.Join(data, "config.json")); err != nil || !strings.Contains(string(b), `"portal"`) {
				t.Fatalf("config.json = %s %v", b, err)
			}

			// A reinstall whose flags differ from the config fails and leaves
			// the running definition as it was.
			fl.mu.Lock()
			fl.calls, fl.onStop = nil, nil
			fl.mu.Unlock()
			r = runEnv(t, env, srv.URL, "install", "--executable", exe, "--", "--permit", "tailscale")
			if r.code != 78 || !strings.Contains(r.stderr, "Started the previous Flats service again") {
				t.Fatalf("conflicting reinstall: %+v", r)
			}
			if again, _ := os.ReadFile(definition); string(again) != string(raw) || !running() {
				t.Fatalf("definition changed or service left stopped: running=%t", running())
			}

			// Loading the new definition fails: the previous one is put back
			// and started again.
			fl.mu.Lock()
			fl.calls = nil
			fl.fail = map[string]int{"bootstrap": 2, "load": 1}
			if goos == "linux" {
				fl.fail = map[string]int{"enable": 1}
			}
			fl.mu.Unlock()
			r = runEnv(t, env, srv.URL, "install", "--executable", exe)
			if r.code == 0 || !strings.Contains(r.stderr, "Restored and started the previous Flats service") {
				t.Fatalf("failed load: %+v", r)
			}
			if again, _ := os.ReadFile(definition); string(again) != string(raw) || !running() {
				t.Fatalf("previous definition not restored and running: running=%t\n%s", running(), again)
			}

			// A foreground host keeps the lock after the service stopped.
			other := filepath.Join(home, "other")
			st, err = store.Open(filepath.Join(other, "flats.db"))
			if err != nil {
				t.Fatal(err)
			}
			st.Close()
			holdLock(t, other)
			r = runEnv(t, env, srv.URL, "install", "--executable", exe, "--data", other)
			if r.code != 78 || !strings.Contains(r.stderr, "stop the running Flats host") || !running() {
				t.Fatalf("foreground host: %+v running=%t", r, running())
			}
		})
	}
}

func TestInstallUninstallStatusWithFakeLaunchd(t *testing.T) {
	ostest.SkipOnWindows(t, "launchd paths use forward slashes")
	_, srv := newFakeAPI(t)
	home := t.TempDir()
	exe := filepath.Join(home, "flats-bin")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	fl := &fakeLaunchctl{}
	hermeticInstall(t, home)
	env := Env{Launchd: fl.run, Home: home, GOOS: "darwin", InstallWait: time.Second}
	data := filepath.Join(home, "data")
	key := filepath.Join(home, "authkey")
	if err := os.WriteFile(key, []byte("tskey-auth-test-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runEnv(t, env, srv.URL, "install", "--executable", exe, "--data", data, "--", "--authkey-file", key)
	if r.code != 0 {
		t.Fatalf("install: %d %s %s", r.code, r.stdout, r.stderr)
	}
	plist, err := os.ReadFile(launchd.PlistPath(home))
	if err != nil {
		t.Fatal(err)
	}
	// The service runs from config.json alone; install wrote the flags there.
	config := filepath.Join(data, "config.json")
	for _, want := range []string{"<string>serve</string>", "<string>--config</string>", "<string>" + config + "</string>", "data/logs/serve.err.log"} {
		if !strings.Contains(string(plist), want) {
			t.Errorf("plist missing %q", want)
		}
	}
	for _, unwanted := range []string{"--data", "--authkey-file"} {
		if strings.Contains(string(plist), unwanted) {
			t.Errorf("plist still has %q:\n%s", unwanted, plist)
		}
	}
	// The key went to flats.db; config.json holds neither it nor its path.
	if raw, err := os.ReadFile(config); err != nil || strings.Contains(string(raw), "tailscale_authkey_file") || strings.Contains(string(raw), "tskey") {
		t.Errorf("config.json = %s, %v", raw, err)
	}
	if !strings.Contains(r.stdout, "Flats is running at "+srv.URL) {
		t.Errorf("stdout: %s", r.stdout)
	}

	r = runEnv(t, env, srv.URL, "status")
	if r.code != 0 || !strings.Contains(r.stdout, "launchd: loaded, running, pid 77") || !strings.Contains(r.stdout, "example.ts.net") {
		t.Errorf("status: %d %s", r.code, r.stdout)
	}

	r = runEnv(t, env, srv.URL, "uninstall")
	if r.code != 0 || !strings.Contains(r.stdout, "Removed") {
		t.Fatalf("uninstall: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(launchd.PlistPath(home)); !os.IsNotExist(err) {
		t.Fatal("plist not removed")
	}
	for _, c := range fl.calls {
		if c[0] != "launchctl" {
			t.Fatalf("unexpected command %v", c)
		}
	}

	env.GOOS = "linux"
	t.Setenv("XDG_CONFIG_HOME", "")
	fl.calls = nil
	if r := runEnv(t, env, srv.URL, "install", "--data", filepath.Join(env.Home, "data")); r.code != 0 || !strings.Contains(r.stdout, "systemd user service") {
		t.Errorf("linux install: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if len(fl.calls) == 0 || fl.calls[0][0] != "systemctl" {
		t.Errorf("linux install should use systemctl, calls %v", fl.calls)
	}
	if _, err := os.Stat(filepath.Join(env.Home, ".config/systemd/user/flats.service")); err != nil {
		t.Errorf("unit not written: %v", err)
	}
	if r := runEnv(t, env, srv.URL, "uninstall"); r.code != 0 || !strings.Contains(r.stdout, "Removed systemd user service") {
		t.Errorf("linux uninstall: %d %s %s", r.code, r.stdout, r.stderr)
	}
	env.GOOS = "freebsd"
	if r := runEnv(t, env, srv.URL, "install"); r.code != ExitError || !strings.Contains(r.stderr, "systemd") {
		t.Errorf("freebsd install: %d %s", r.code, r.stderr)
	}
}

func TestUnlistedNoticeMatchesCore(t *testing.T) {
	if unlistedNotice != core.UnlistedNotice {
		t.Fatalf("cli notice drifted from core:\n%q\n%q", unlistedNotice, core.UnlistedNotice)
	}
}

func TestPublicURLsAlwaysCarryTheNotice(t *testing.T) {
	api, srv := newFakeAPI(t)
	unlisted := `{"slug": "blog", "visibility": "public-unlisted", "live_version": 1, "private_url": "https://blog.ts",
	              "public_url": "https://blog.portal.example", "public_notice": "` + core.UnlistedNotice + `", "versions": 1}`
	// An older server may send a public URL without a notice.
	bare := `{"slug": "shop", "visibility": "public-listed", "live_version": 1, "private_url": "https://shop.ts",
	          "public_url": "https://shop.portal.example", "versions": 1}`
	private := `{"slug": "notes", "visibility": "private", "private_url": "https://notes.ts", "versions": 0}`
	api.handle("GET /api/flats", 200, `{"flats": [`+unlisted+`,`+bare+`,`+private+`]}`)
	api.handle("GET /api/flats/shop", 200, bare)
	api.handle("POST /api/flats/shop/deploy", 200, `{"flat": `+bare+`, "version": 1, "health": {"path": "/", "status": 200, "ok": true}}`)
	api.handle("POST /api/flats/shop/visibility", 200, `{"status": "done", "flat": `+bare+`}`)
	api.handle("GET /api/status", 200, `{"ok": true, "system": {"public": {"kind": "portal", "enabled": true,
	   "hosts": [{"host": "blog", "url": "https://blog.portal.example", "state": "ready"}]}}}`)

	r := run(t, srv.URL, "", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "https://blog.portal.example (*)") ||
		!strings.Contains(r.stdout, "blog: "+core.UnlistedNotice) || !strings.Contains(r.stdout, "shop: "+publicURLNotice) ||
		strings.Contains(r.stdout, "notes:") {
		t.Errorf("list must annotate every public URL:\n%s", r.stdout)
	}
	for _, args := range [][]string{{"info", "shop"}, {"deploy", "--flat", "shop", "--version", "1"}, {"visibility", "shop", "public-listed"}} {
		r := run(t, srv.URL, "", args...)
		if r.code != 0 || !strings.Contains(r.stdout, "https://shop.portal.example") || !strings.Contains(r.stdout, publicURLNotice) {
			t.Errorf("%v must print the notice with the public URL: %d\n%s%s", args, r.code, r.stdout, r.stderr)
		}
	}
	r = runEnv(t, Env{GOOS: "linux"}, srv.URL, "status")
	if r.code != 0 || !strings.Contains(r.stdout, "https://blog.portal.example") || !strings.Contains(r.stdout, publicURLNotice+" "+signInHostsNote) {
		t.Errorf("status must print the notice with public hosts, and the exception of Portal sign-in:\n%s", r.stdout)
	}
}

func TestFlatLinksWithoutPrivateURL(t *testing.T) {
	for _, tt := range []struct {
		name   string
		fields string
		link   string
		notice string
	}{
		{"public", `"private_url":"","public_url":"https://notes.example","public_notice":"Anyone can open this flat."`, "https://notes.example", "Anyone can open this flat."},
		{"public notice fallback", `"public_url":"https://notes.example"`, "https://notes.example", publicURLNotice},
		{"unpublished", `"private_links_off":true,"connection_state":"unavailable"`, "no link yet (unavailable)", ""},
		{"provider error", `"private_links_off":true,"connection_state":"error"`, "no link yet (error)", ""},
		{"private unchanged", `"private_url":"https://notes.ts","private_state":"starting","private_detail":"connecting"`, "https://notes.ts", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api, srv := newFakeAPI(t)
			flat := `{"slug":"notes","visibility":"public",` + tt.fields + `}`
			api.handle("GET /api/flats", 200, `{"flats":[`+flat+`]}`)
			api.handle("GET /api/flats/notes", 200, flat)
			api.handle("POST /api/flats/notes/deploy", 200, `{"flat":`+flat+`,"version":1}`)
			api.handle("POST /api/flats/notes/rollback", 200, `{"flat":`+flat+`,"version":1}`)
			api.handle("POST /api/flats/old-notes/rename", 200, flat)
			for _, args := range [][]string{
				{"list"}, {"info", "notes"}, {"deploy", "--flat", "notes", "--version", "1"},
				{"rollback", "notes"}, {"rename", "old-notes", "notes"},
			} {
				t.Run(args[0], func(t *testing.T) {
					r := run(t, srv.URL, "", args...)
					if r.code != ExitOK || r.stderr != "" || !strings.Contains(r.stdout, tt.link) {
						t.Fatalf("link: %+v", r)
					}
					if tt.notice != "" {
						if !strings.Contains(r.stdout, tt.notice) || strings.Contains(r.stdout, "private:") || strings.Contains(r.stdout, "no link yet") {
							t.Fatalf("public link: %s", r.stdout)
						}
					} else if strings.Contains(r.stdout, publicURLNotice) || strings.Contains(r.stdout, "public:") || strings.Contains(r.stdout, "(*)") {
						t.Fatalf("unexpected public link notice: %s", r.stdout)
					}
					if tt.name == "private unchanged" && args[0] != "list" && !strings.Contains(r.stdout, "  private: https://notes.ts\n  starting: connecting (`flats info` shows when it is ready)\n") {
						t.Fatalf("private link changed: %s", r.stdout)
					}
				})
			}
		})
	}
}

func TestUnknownFlatIsAnError(t *testing.T) {
	api, srv := newFakeAPI(t)
	// Older servers answer the events and versions lists of a missing flat
	// with empty 200s; the CLI must still fail.
	api.handle("GET /api/flats/nope/logs", 200, `{"events": null}`)
	api.handle("GET /api/flats/nope/versions", 200, `{"versions": null}`)
	for _, args := range [][]string{{"logs", "nope"}, {"logs", "nope", "--follow"}, {"logs", "nope", "--json"}, {"versions", "nope"}, {"versions", "nope", "--json"}, {"info", "nope"}} {
		r := run(t, srv.URL, "", args...)
		msg := r.stderr + r.stdout
		if r.code != ExitError || !strings.Contains(msg, `flat \"nope\" not found`) && !strings.Contains(msg, `flat "nope" not found`) {
			t.Errorf("%v: want exit 1 with a not-found message, got %d\n%s", args, r.code, msg)
		}
	}

	// A flat deleted while following its logs ends the follow with an error.
	api.handle("GET /api/flats/gone", 200, `{"slug": "gone"}`)
	var mu sync.Mutex
	calls := 0
	api.routes["GET /api/flats/gone/logs"] = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			io.WriteString(w, `{"events": [{"id": 1, "time": "2026-10-03T00:00:00Z", "level": "info", "kind": "deploy", "message": "v1 live"}]}`)
			return
		}
		w.WriteHeader(404)
		io.WriteString(w, `{"error": "flat \"gone\": not found"}`)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	env := Env{Stdout: &out, Stderr: &errb, PollInterval: 5 * time.Millisecond,
		Getenv: func(k string) string {
			if k == "FLATS_URL" {
				return srv.URL
			}
			return ""
		}}
	code := Run(ctx, []string{"logs", "gone", "-f"}, env)
	if ctx.Err() != nil || code != ExitError || !strings.Contains(errb.String(), "no longer exists") || !strings.Contains(out.String(), "v1 live") {
		t.Fatalf("follow must stop on 404: exit %d, ctx %v\n%s%s", code, ctx.Err(), out.String(), errb.String())
	}
}

// hermeticInstall wires the real install config hook and keeps every
// default data directory inside home, so install never touches the user's
// own Flats data.
func hermeticInstall(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("FLATS_DATA", filepath.Join(home, "data"))
	t.Setenv("FLATS_CONFIG", "")
	EnsureConfig = flatsapp.EnsureConfig
	t.Cleanup(func() { EnsureConfig = nil })
}

func TestDocsTypeOutput(t *testing.T) {
	api, srv := newFakeAPI(t)
	flat := `{"slug":"notes","name":"Notes","type":"docs","visibility":"private","live_version":1,"versions":1,"live":{"number":1,"type":"docs","kind":"server","files":2,"size":100},"draft":{"revision":2,"type":"docs","base_version":1,"dirty":true}}`
	api.handle("GET /api/flats", 200, `{"flats":[`+flat+`]}`)
	api.handle("GET /api/flats/notes", 200, flat)
	api.handle("GET /api/flats/notes/versions", 200, `{"versions":[{"number":1,"type":"docs","kind":"server","files":2,"size":100}]}`)
	for _, args := range [][]string{{"list"}, {"info", "notes"}, {"versions", "notes"}} {
		t.Run(args[0], func(t *testing.T) {
			r := run(t, srv.URL, "", args...)
			if r.code != 0 || !strings.Contains(r.stdout, "docs") {
				t.Fatalf("%d %s %s", r.code, r.stdout, r.stderr)
			}
		})
	}
}

func TestDeployDocumentRunsAtOnce(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.handle("POST /api/flats/notes/document", 201, `{"flat": {"slug": "notes", "type": "docs", "visibility": "private", "live_version": 3, "running": true, "private_url": "http://notes.localhost:7878"}}`)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"index.md": "# Notes", "flats.json": `{"type":"docs"}`})
	r := run(t, srv.URL, "", "save-document", "notes", dir)
	if r.code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if want := "Saved document notes; it is running now (private) at http://notes.localhost:7878. Documents have no publish step."; !strings.Contains(r.stdout, want) || strings.Contains(r.stdout, "Draft") || strings.Contains(r.stdout, "publish`") {
		t.Fatalf("stdout:\n%s", r.stdout)
	}
}

func TestSaveDocumentWithoutPrivateURL(t *testing.T) {
	for _, tt := range []struct {
		name   string
		fields string
		link   string
		notice string
	}{
		{"public", `"private_url":"","public_url":"https://notes.example","public_notice":"Anyone can open this flat."`, "at https://notes.example", "Anyone can open this flat."},
		{"public notice fallback", `"public_url":"https://notes.example"`, "at https://notes.example", publicURLNotice},
		{"no link", `"connection_state":"unavailable"`, "with no link yet (unavailable)", ""},
		{"provider error", `"connection_state":"error"`, "with no link yet (error)", ""},
		{"private preferred", `"private_url":"http://notes.localhost:7878","public_url":"https://notes.example"`, "at http://notes.localhost:7878", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api, srv := newFakeAPI(t)
			api.handle("POST /api/flats/notes/document", 201, `{"flat":{"slug":"notes","type":"docs","visibility":"public","running":true,`+tt.fields+`}}`)
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{"index.md": "# Notes"})
			r := run(t, srv.URL, "", "save-document", "notes", dir)
			want := "Saved document notes; it is running now (public) " + tt.link + ". Documents have no publish step.\n"
			if tt.notice != "" {
				want += "  note: " + tt.notice + "\n"
			}
			if r.code != ExitOK || r.stderr != "" || r.stdout != want {
				t.Fatalf("save-document: %+v; want stdout %q", r, want)
			}
		})
	}
}

func TestInfoAndListDocument(t *testing.T) {
	api, srv := newFakeAPI(t)
	doc := `{"slug": "notes", "name": "Notes", "type": "docs", "running": true, "visibility": "private", "publication": "published", "live_version": 3, "versions": 3,
  "draft": {"revision": 3, "base_version": 3, "type": "docs"}, "live": {"number": 3, "kind": "server", "type": "docs"}, "private_url": "http://notes.localhost:7878", "disk_bytes": 900}`
	api.handle("GET /api/flats/notes", 200, doc)
	api.handle("GET /api/flats", 200, `{"flats": [`+doc+`]}`)
	r := run(t, srv.URL, "", "info", "notes")
	if r.code != 0 || !strings.Contains(r.stdout, "document:   running (no Draft, versions or publish step)") {
		t.Fatalf("info: %d %s %s", r.code, r.stdout, r.stderr)
	}
	for _, hidden := range []string{"publication:", "Draft:", "version 3", "versions:"} {
		if strings.Contains(r.stdout, hidden) {
			t.Errorf("document info shows %q:\n%s", hidden, r.stdout)
		}
	}
	r = run(t, srv.URL, "", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "running") || strings.Contains(r.stdout, "v3") {
		t.Fatalf("list: %d %s", r.code, r.stdout)
	}
}
