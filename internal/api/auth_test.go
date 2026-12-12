package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/api"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/store"
)

// authEnv serves the API with a local credential on a clock that the test sets.
type authEnv struct {
	url, cred, dir string
	svc            *core.Service
	clock          atomic.Pointer[time.Time]
}

func newAuthEnv(t *testing.T, wrap func(http.Handler) http.Handler) *authEnv {
	t.Helper()
	e := &authEnv{dir: t.TempDir(), cred: core.LocalCredentialPrefix + strings.Repeat("A", 43)}
	start := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	e.clock.Store(&start)
	_, e.svc = setupWith(t, e.dir, func(c *core.Config) { c.Now = func() time.Time { return *e.clock.Load() } })
	var h http.Handler = (&api.Server{Svc: e.svc, LocalCredential: e.cred}).Handler()
	if wrap != nil {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

func (e *authEnv) advance(d time.Duration) {
	next := e.clock.Load().Add(d)
	e.clock.Store(&next)
}

// call sends one request as the CLI does, with Authorization: Bearer cred when cred is not empty.
func (e *authEnv) call(t *testing.T, method, path, cred, body string, hdr ...string) (int, http.Header, map[string]any) {
	t.Helper()
	r, err := http.NewRequest(method, e.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-Flats-Client", "cli")
	if cred != "" {
		r.Header.Set("Authorization", "Bearer "+cred)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Add(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s: %d %q", method, path, res.StatusCode, raw)
	}
	out["raw"] = string(raw)
	return res.StatusCode, res.Header, out
}

func reqWith(remote, local string, hdr ...string) *http.Request {
	r := httptest.NewRequest("GET", "/api/auth", nil)
	r.RemoteAddr = remote
	if local != "" {
		addr, _ := net.ResolveTCPAddr("tcp", local)
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	return r
}

// The loopback test of rule 1: both addresses loopback, also ::1 and ::ffff:127.0.0.1, and every other request remote.
func TestLoopbackRequest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		r    *http.Request
		want bool
	}{
		{"loopback", reqWith("127.0.0.1:5000", "127.0.0.1:7878"), true},
		{"::1", reqWith("[::1]:5000", "[::1]:7878"), true},
		{"::ffff:127.0.0.1", reqWith("[::ffff:127.0.0.1]:5000", "127.0.0.1:7878"), true},
		{"127.0.0.2", reqWith("127.0.0.2:5000", "127.0.0.1:7878"), true},
		{"Forwarded", reqWith("127.0.0.1:5000", "127.0.0.1:7878", "Forwarded", "for=1.2.3.4"), false},
		{"X-Forwarded-For", reqWith("127.0.0.1:5000", "127.0.0.1:7878", "X-Forwarded-For", "1.2.3.4"), false},
		{"X-Forwarded-Host", reqWith("127.0.0.1:5000", "127.0.0.1:7878", "X-Forwarded-Host", "flats.example.com"), false},
		{"X-Forwarded-Proto", reqWith("127.0.0.1:5000", "127.0.0.1:7878", "X-Forwarded-Proto", "https"), false},
		{"X-Real-Ip", reqWith("127.0.0.1:5000", "127.0.0.1:7878", "X-Real-IP", "1.2.3.4"), false},
		{"Tailscale-User-Login", reqWith("127.0.0.1:5000", "127.0.0.1:7878", "Tailscale-User-Login", "ann@example.com"), false},
		{"an empty forwarding header", reqWith("127.0.0.1:5000", "127.0.0.1:7878", "X-Forwarded-For", ""), false},
		{"a remote source", reqWith("100.64.0.7:5000", "127.0.0.1:7878"), false},
		{"a remote destination", reqWith("127.0.0.1:5000", "192.168.1.5:7878"), false},
		{"no local address", reqWith("127.0.0.1:5000", ""), false},
		{"a console domain", reqWith("127.0.0.1:5000", "127.0.0.1:7878").WithContext(core.WithConsoleDomain(
			context.WithValue(context.Background(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7878}), "tailscale", "flats")), false},
	} {
		if got := api.LoopbackRequest(c.r); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// A request through a declared external origin is remote.
	var got *bool
	g := &api.HostGuard{Hosts: func() []string { return []string{"127.0.0.1"} }, Ports: []string{"7878"},
		ExternalOrigins: func() []string { return []string{"https://flats.example.com"} },
		Next:            http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { v := api.LoopbackRequest(r); got = &v })}
	for host, want := range map[string]bool{"flats.example.com": false, "127.0.0.1:7878": true} {
		r := reqWith("127.0.0.1:5000", "127.0.0.1:7878")
		r.Host, got = host, nil
		g.ServeHTTP(httptest.NewRecorder(), r)
		if got == nil || *got != want {
			t.Errorf("Host %s: %v, want %v", host, got, want)
		}
	}
}

// The credential check of a host command: 401 with the challenge without a credential and for every credential that
// is not valid, each with the same body, also for a value that differs from the local credential only at its end; 403
// for a valid client token; the local credential passes; a remote request gets 403 before any check; another route
// still serves a request without a credential (rules 7, 9, 38, 49 and 66 to 67).
func TestHostCommandCredentials(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t, nil)
	code, h, body := e.call(t, "GET", "/api/auth", "", "")
	problems, _ := body["problems"].([]any)
	if code != 401 || h.Get("WWW-Authenticate") != `Bearer realm="flats"` || h.Get("Cache-Control") != "no-store" || body["category"] != "unauthenticated" ||
		len(problems) != 1 || !strings.Contains(problems[0].(map[string]any)["fix"].(string), "sudo -u") {
		t.Fatalf("no credential: %d %v %s", code, h, body["raw"])
	}
	create := func(name, scope, expires string) string {
		t.Helper()
		code, _, body := e.call(t, "POST", "/api/tokens", e.cred, `{"name":"`+name+`","scope":"`+scope+`","expires":"`+expires+`"}`)
		if code != 201 {
			t.Fatalf("create %s: %d %s", name, code, body["raw"])
		}
		return body["value"].(string)
	}
	agent, reader, revoked := create("ci", "agent", "1h"), create("reader", "read", ""), create("gone", "agent", "")
	if code, _, body := e.call(t, "DELETE", "/api/tokens/gone", e.cred, ""); code != 200 {
		t.Fatalf("revoke: %d %s", code, body["raw"])
	}
	for _, c := range []struct{ method, path, cred string }{
		{"GET", "/api/auth", agent}, {"GET", "/api/tokens", agent}, {"POST", "/api/tokens", agent}, {"DELETE", "/api/tokens/reader", agent},
		{"GET", "/api/auth", reader}, {"GET", "/api/tokens", reader},
	} {
		if code, _, body := e.call(t, c.method, c.path, c.cred, `{"name":"x","scope":"agent"}`); code != 403 || body["category"] != "forbidden" || !strings.Contains(body["error"].(string), "never calls a host command") {
			t.Errorf("%s %s with a token: %d %s", c.method, c.path, code, body["raw"])
		}
	}
	e.advance(time.Hour)
	var bodies []string
	for _, c := range []struct {
		name string
		hdr  []string
	}{
		{"another local credential", []string{"Authorization", "Bearer " + core.LocalCredentialPrefix + "wrong"}},
		{"the local credential without its last byte", []string{"Authorization", "Bearer " + e.cred[:len(e.cred)-1]}},
		{"the local credential and one more byte", []string{"Authorization", "Bearer " + e.cred + "A"}},
		{"the local credential with another last byte", []string{"Authorization", "Bearer " + e.cred[:len(e.cred)-1] + "B"}},
		{"the bare prefix of a local credential", []string{"Authorization", "Bearer " + core.LocalCredentialPrefix}},
		{"an unknown token", []string{"Authorization", "Bearer flats_tk_unknown"}},
		{"a revoked token", []string{"Authorization", "Bearer " + revoked}},
		{"an expired token", []string{"Authorization", "Bearer " + agent}},
		{"no prefix", []string{"Authorization", "Bearer abc"}},
		{"another scheme", []string{"Authorization", "Basic YTpi"}},
		{"two headers", []string{"Authorization", "Bearer " + e.cred, "Authorization", "Bearer " + e.cred}},
	} {
		code, h, body := e.call(t, "GET", "/api/auth", "", "", c.hdr...)
		if code != 401 || h.Get("WWW-Authenticate") != `Bearer realm="flats", error="invalid_token"` || strings.Contains(body["raw"].(string), "flats_") {
			t.Errorf("%s: %d %v %s", c.name, code, h, body["raw"])
		}
		bodies = append(bodies, body["raw"].(string))
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("the answers differ:\n%s\n%s", bodies[0], b)
		}
	}
	if code, _, body := e.call(t, "GET", "/api/auth", e.cred, ""); code != 200 || body["loopback"] != "open" || body["tokens"] != 2.0 {
		t.Fatalf("the local credential: %d %s", code, body["raw"])
	}
	// A remote request gets 403, with or without a credential.
	for _, cred := range []string{e.cred, ""} {
		if code, _, body := e.call(t, "GET", "/api/auth", cred, "", "X-Forwarded-For", "203.0.113.9"); code != 403 || body["category"] != "forbidden" || !strings.Contains(body["error"].(string), "only on the Flats host") {
			t.Errorf("remote with %q: %d %s", cred, code, body["raw"])
		}
	}
	if code, _, body := e.call(t, "GET", "/api/status", "", ""); code != 200 {
		t.Errorf("/api/status without a credential: %d %s", code, body["raw"])
	}
}

// A request that arrives from another address, or on a console domain, is remote on a real listener too.
func TestHostCommandRemoteArrivals(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(http.Handler) http.Handler{
		"another source": func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.RemoteAddr = "100.64.0.7:4444"; h.ServeHTTP(w, r) })
		},
		"a console domain": func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r.WithContext(core.WithConsoleDomain(r.Context(), "tailscale", "flats")))
			})
		},
	} {
		e := newAuthEnv(t, wrap)
		if code, _, body := e.call(t, "GET", "/api/tokens", e.cred, ""); code != 403 || body["category"] != "forbidden" {
			t.Errorf("%s: %d %s", name, code, body["raw"])
		}
	}
}

// The host commands through their routes with the local credential: each answer, the audit rows with via cli and the
// actor `the host CLI`, and no value in an answer or a row but the token's creation (rules 15 to 17, 34 to 38, 52 and
// 73).
func TestHostCommandRoutes(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t, nil)
	const secret = "distinct-client-secret-5521"
	steps := []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"PUT", "/api/auth/oidc", `{"issuer":"https://idp.example.com/","client_id":"flats","allow":["Ann@Example.com"]}`, 200, "(sequence 1)"},
		{"PUT", "/api/auth/oidc", `{"issuer":"https://idp.example.com","client_id":"flats","allow":["ann@example.com"],"extra":1}`, 400, "the body must be"},
		{"PATCH", "/api/auth/oidc", `{"add":["sub:42"]}`, 200, "2 entries (sequence 2)"},
		{"PUT", "/api/auth/oidc/secret", `{"value":"` + secret + `","issuer":"https://idp.example.com","client_id":"flats"`, 400, "three strings"},
		{"PUT", "/api/auth/oidc/secret", `{"value":"` + secret + `","issuer":"https://idp.example.com","client_id":"flats"}`, 200, "is stored for issuer https://idp.example.com"},
		{"GET", "/api/auth", "", 200, `"stored": true`},
		{"DELETE", "/api/auth/oidc/secret", "", 200, "removed"},
		{"DELETE", "/api/auth/oidc/secret", "", 404, "no client secret"},
		{"DELETE", "/api/auth/oidc", "", 200, "console sign-in is off"},
		{"GET", "/api/auth", "", 200, `"oidc": null`},
		{"POST", "/api/tokens", `{"name":"ci","scope":"agent"}`, 201, `"value": "flats_tk_`},
		{"POST", "/api/tokens", `{"name":"ci","scope":"read"}`, 409, "a token named ci exists"},
		{"GET", "/api/tokens", "", 200, `"name": "ci"`},
		{"DELETE", "/api/tokens/ci", "", 200, "token ci revoked"},
		{"DELETE", "/api/tokens/ci", "", 404, `no token is named \"ci\"`},
	}
	var value string
	for _, s := range steps {
		code, _, body := e.call(t, s.method, s.path, e.cred, s.body)
		raw := body["raw"].(string)
		if code != s.code || !strings.Contains(raw, s.want) {
			t.Errorf("%s %s %s: %d %s; want %d with %q", s.method, s.path, s.body, code, raw, s.code, s.want)
		}
		if strings.Contains(raw, secret) {
			t.Errorf("%s %s answers the client secret", s.method, s.path)
		}
		if v, ok := body["value"].(string); ok {
			value = v
		} else if value != "" && strings.Contains(raw, value) {
			t.Errorf("%s %s answers the token value", s.method, s.path)
		}
	}
	rd, err := store.OpenAuditReader(filepath.Join(e.dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	rows, err := rd.List(context.Background(), store.AuditQuery{}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, r := range rows {
		kinds = append(kinds, r.Kind+" "+r.Name)
		if r.Via != "cli" || r.Actor != core.HostCLIActor || strings.Contains(string(r.Data), secret) || strings.Contains(string(r.Data), value) {
			t.Errorf("row %+v", r)
		}
	}
	want := "auth.oidc.set ,auth.oidc.set ,key.set console-oidc,key.delete console-oidc,auth.oidc.off ,token.create ci,token.revoke ci"
	if strings.Join(kinds, ",") != want {
		t.Errorf("rows = %s\nwant %s", strings.Join(kinds, ","), want)
	}
}
