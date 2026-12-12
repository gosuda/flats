package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/store"
)

// token makes a client token as `flats token create` does and returns its value.
func (e *authEnv) token(t *testing.T, name, scope, expires string) string {
	t.Helper()
	tok, err := e.svc.CreateClientToken(t.Context(), core.TokenRequest{Name: name, Scope: scope, Expires: expires}, core.ViaCLI)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return tok.Value
}

// console sends a request the way the console page does, with Authorization: auth when auth is not empty.
func (e *authEnv) console(t *testing.T, method, path, auth, body string, hdr ...string) (int, map[string]any) {
	t.Helper()
	r, _ := http.NewRequest(method, e.url+path, strings.NewReader(body))
	r.Header.Set("X-Flats-Console", "1")
	r.Header.Set("Origin", e.url)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Content-Type", "application/json")
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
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
	return res.StatusCode, out
}

// The credential check of /api: a request without a credential works as before, a valid token of either scope reads,
// a read token changes nothing, and every credential that is not valid gets one 401 with the challenge of a sent token,
// never the answer of a request without a credential (rules 6, 9, 39, 40, 42, 66 and 67).
func TestCredentialOnAPI(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t, nil)
	agent, reader, expiring, revoked := e.token(t, "ci", "agent", ""), e.token(t, "reader", "read", ""), e.token(t, "soon", "agent", "1h"), e.token(t, "gone", "agent", "")
	if code, _, body := e.call(t, "DELETE", "/api/tokens/gone", e.cred, ""); code != 200 {
		t.Fatalf("revoke: %d %s", code, body["raw"])
	}
	for _, cred := range []string{"", agent, reader, expiring} {
		if code, _, body := e.call(t, "GET", "/api/flats", cred, ""); code != 200 {
			t.Errorf("GET /api/flats with %.12q: %d %s", cred, code, body["raw"])
		}
	}
	if code, _, body := e.call(t, "POST", "/api/flats", agent, `{"slug":"by-agent"}`); code != 201 {
		t.Fatalf("create with an agent token: %d %s", code, body["raw"])
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/flats", `{"slug":"by-reader"}`},
		{"PUT", "/api/flats/by-agent/draft", `{"files":[]}`},
		{"POST", "/api/flats/by-agent/visibility", `{"visibility":"public"}`},
		{"DELETE", "/api/flats/by-agent", ""},
	} {
		code, _, body := e.call(t, c.method, c.path, reader, c.body)
		if code != 403 || body["category"] != "forbidden" || body["error"] != "This token has the read scope." {
			t.Errorf("%s %s with a read token: %d %s", c.method, c.path, code, body["raw"])
		}
	}
	head, _ := http.NewRequest("HEAD", e.url+"/api/flats/by-agent", nil)
	head.Header.Set("Authorization", "Bearer "+reader)
	if res, err := http.DefaultClient.Do(head); err != nil || res.StatusCode != 200 {
		t.Errorf("HEAD with a read token: %v %v", res, err)
	} else {
		res.Body.Close()
	}
	e.advance(time.Hour)
	var bodies []string
	for _, c := range []struct {
		name string
		hdr  []string
	}{
		{"an unknown token", []string{"Authorization", "Bearer flats_tk_unknown"}},
		{"a revoked token", []string{"Authorization", "Bearer " + revoked}},
		{"an expired token", []string{"Authorization", "Bearer " + expiring}},
		{"a token without its last byte", []string{"Authorization", "Bearer " + agent[:len(agent)-1]}},
		{"no prefix", []string{"Authorization", "Bearer abc"}},
		{"another scheme", []string{"Authorization", "Basic YTpi"}},
		{"two headers", []string{"Authorization", "Bearer " + agent, "Authorization", "Bearer " + agent}},
	} {
		for _, method := range []string{"GET", "POST"} {
			code, h, body := e.call(t, method, "/api/flats", "", `{"slug":"by-bad"}`, c.hdr...)
			problems, _ := body["problems"].([]any)
			if code != 401 || h.Get("WWW-Authenticate") != `Bearer realm="flats", error="invalid_token"` || body["category"] != "unauthenticated" ||
				len(problems) != 1 || !strings.Contains(problems[0].(map[string]any)["fix"].(string), "flats token create NAME --scope agent") ||
				strings.Contains(body["raw"].(string), "flats_") {
				t.Errorf("%s, %s: %d %v %s", c.name, method, code, h, body["raw"])
			}
			bodies = append(bodies, body["raw"].(string))
		}
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("the answers differ:\n%s\n%s", bodies[0], b)
		}
	}
	if code, _, _ := e.call(t, "GET", "/api/flats/by-bad", "", ""); code != 404 {
		t.Errorf("a refused credential created a flat: %d", code)
	}
	// The guard of the surface answers first, and a cookie is no credential (rules 6 and 9).
	if code, _, body := e.call(t, "GET", "/api/flats", "flats_tk_unknown", "", "Sec-Fetch-Site", "cross-site"); code != 403 || !strings.Contains(body["error"].(string), "cross-site") {
		t.Errorf("a cross-site request with a token: %d %s", code, body["raw"])
	}
	if code, _, body := e.call(t, "GET", "/api/flats", "", "", "Cookie", "flats_session=flats_tk_unknown"); code != 200 {
		t.Errorf("a cookie: %d %s", code, body["raw"])
	}
}

// A store error in the token lookup answers 500, and the request does not go on as one without a credential. With the
// database closed, /api/status still answers a request without one.
func TestTokenLookupStoreError(t *testing.T) {
	t.Parallel()
	var st *store.Store
	srv, svc := setupWith(t, t.TempDir(), func(c *core.Config) { st = c.Store })
	tok, err := svc.CreateClientToken(t.Context(), core.TokenRequest{Name: "ci", Scope: "agent"}, core.ViaCLI)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if code, body := req(t, "GET", srv.URL+"/api/status", nil, nil); code != 200 || body["ok"] != true {
		t.Fatalf("no credential on a closed database: %d %v", code, body)
	}
	if code, body := req(t, "GET", srv.URL+"/api/status", nil, map[string]string{"Authorization": "Bearer " + tok.Value}); code != 500 || body["ok"] != nil {
		t.Errorf("a token on a closed database: %d %v", code, body)
	}
}

// The local credential acts as the CLI on the host, also without the CLI header, and only on a loopback request
// (rules 49, 51, 52 and 59).
func TestLocalCredentialOnAPI(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t, nil)
	r, _ := http.NewRequest("POST", e.url+"/api/flats", strings.NewReader(`{"slug":"site"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+e.cred)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 201 {
		t.Fatalf("create: %d", res.StatusCode)
	}
	code, _, body := e.call(t, "DELETE", "/api/flats/site", e.cred, "")
	approval, _ := body["approval"].(map[string]any)
	if code != 202 || approval["requested_by"] != "cli" {
		t.Fatalf("delete: %d %s", code, body["raw"])
	}
	_, _, logs := e.call(t, "GET", "/api/flats/site/logs", "", "")
	if !strings.Contains(logs["raw"].(string), "flat created via cli") || !strings.Contains(logs["raw"].(string), "delete requested via cli;") {
		t.Errorf("events: %s", logs["raw"])
	}
	for _, hdr := range [][]string{{"X-Forwarded-For", "203.0.113.9"}, {"Forwarded", "for=203.0.113.9"}} {
		code, _, body := e.call(t, "GET", "/api/flats", e.cred, "", hdr...)
		if code != 403 || body["category"] != "forbidden" || !strings.Contains(body["error"].(string), "the local credential works only on the host") {
			t.Errorf("remote with %s: %d %s", hdr[0], code, body["raw"])
		}
	}
}

// A request that a token authenticates names the token in the approval it requests and in the flat events; a repeated
// request keeps the first requester. A revocation refuses the token at the next request, and the name stays. A request
// without a credential names no one, and no answer holds a token value (rules 45, 46, 59 and 66).
func TestTokenRecords(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t, nil)
	ci, other := e.token(t, "ci", "agent", ""), e.token(t, "other", "agent", "")
	if code, _, body := e.call(t, "POST", "/api/flats", ci, `{"slug":"site"}`); code != 201 {
		t.Fatalf("create: %d %s", code, body["raw"])
	}
	code, _, body := e.call(t, "DELETE", "/api/flats/site", ci, "")
	approval, _ := body["approval"].(map[string]any)
	id, _ := approval["id"].(string)
	if code != 202 || approval["requested_by"] != "token:ci" {
		t.Fatalf("delete: %d %s", code, body["raw"])
	}
	if code, _, body := e.call(t, "DELETE", "/api/flats/site", other, ""); code != 202 || body["approval"].(map[string]any)["id"] != id ||
		body["approval"].(map[string]any)["requested_by"] != "token:ci" {
		t.Errorf("a repeated request: %d %s", code, body["raw"])
	}
	_, _, logs := e.call(t, "GET", "/api/flats/site/logs", "", "")
	for _, want := range []string{`flat created via cli with token \"ci\"`, `delete requested via cli with token \"ci\";`} {
		if !strings.Contains(logs["raw"].(string), want) {
			t.Errorf("no event with %s: %s", want, logs["raw"])
		}
	}
	if code, _, body := e.call(t, "DELETE", "/api/tokens/ci", e.cred, ""); code != 200 {
		t.Fatalf("revoke: %d %s", code, body["raw"])
	}
	if code, h, body := e.call(t, "GET", "/api/flats", ci, ""); code != 401 || h.Get("WWW-Authenticate") != `Bearer realm="flats", error="invalid_token"` ||
		body["category"] != "unauthenticated" {
		t.Errorf("the revoked token at the next request: %d %v %s", code, h, body["raw"])
	}
	if code, _, body := e.call(t, "GET", "/api/approvals/"+id, "", ""); code != 200 || body["requested_by"] != "token:ci" {
		t.Errorf("after the revocation: %d %s", code, body["raw"])
	}
	e.call(t, "POST", "/api/flats", "", `{"slug":"open"}`)
	if code, _, body := e.call(t, "DELETE", "/api/flats/open", "", ""); code != 202 || strings.Contains(body["raw"].(string), "requested_by") {
		t.Errorf("without a credential: %d %s", code, body["raw"])
	}
	for _, path := range []string{"/api/approvals", "/api/flats/site/logs", "/api/flats"} {
		if _, _, body := e.call(t, "GET", path, "", ""); strings.Contains(body["raw"].(string), ci) || strings.Contains(body["raw"].(string), other) {
			t.Errorf("%s holds a token value", path)
		}
	}
}

// The last use of a token is written at most once a minute, with the network it arrived on; a refused credential writes
// nothing (rule 44).
func TestTokenLastUse(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, from string
		wrap       func(http.Handler) http.Handler
	}{
		{"loopback", "local", nil},
		{"another address", "listener", func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.RemoteAddr = "203.0.113.9:4444"; h.ServeHTTP(w, r) })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newAuthEnv(t, c.wrap)
			value := e.token(t, "ci", "agent", "")
			// The token list is a host command, which needs a loopback request: read it from the store of the host.
			lastUse := func() (any, any) {
				t.Helper()
				list, err := e.svc.ListClientTokens(t.Context())
				if err != nil || len(list) != 1 {
					t.Fatalf("list: %v %v", list, err)
				}
				if list[0].LastUsedAt == nil {
					return nil, list[0].LastUsedFrom
				}
				return list[0].LastUsedAt.UTC().Format(time.RFC3339), list[0].LastUsedFrom
			}
			if at, from := lastUse(); at != nil || from != "" {
				t.Fatalf("a new token: %v %v", at, from)
			}
			e.call(t, "GET", "/api/flats", value[:len(value)-1], "")
			if at, _ := lastUse(); at != nil {
				t.Fatalf("a refused value wrote %v", at)
			}
			start := e.clock.Load().UTC()
			for _, step := range []struct {
				after time.Duration
				want  time.Time
			}{
				{0, start},
				{59 * time.Second, start},
				{time.Second, start.Add(time.Minute)},
				{30 * time.Second, start.Add(time.Minute)},
			} {
				e.advance(step.after)
				if code, _, body := e.call(t, "GET", "/api/flats", value, ""); code != 200 {
					t.Fatalf("GET: %d %s", code, body["raw"])
				}
				if at, from := lastUse(); at != step.want.Format(time.RFC3339) || from != c.from {
					t.Errorf("after %s: %v from %v, want %s from %s", e.clock.Load().Sub(start), at, from, step.want.Format(time.RFC3339), c.from)
				}
			}
		})
	}
}

// /console/api answers 403 to a request with Authorization, after its guard, whatever the credential: a client token
// never opens the console or decides an approval there. A request of the console names the console as its requester
// (rules 8, 11, 59 and 62).
func TestConsoleRefusesAuthorization(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t, nil)
	agent := e.token(t, "ci", "agent", "")
	e.call(t, "POST", "/api/flats", "", `{"slug":"site"}`)
	_, _, body := e.call(t, "DELETE", "/api/flats/site", "", "")
	id := body["approval"].(map[string]any)["id"].(string)
	if code, body := e.console(t, "GET", "/console/api/flats", "", ""); code != 200 {
		t.Fatalf("the console: %d %s", code, body["raw"])
	}
	for _, auth := range []string{"Bearer " + agent, "Bearer flats_tk_unknown", "Bearer " + e.cred, "Basic YTpi", "Bearer"} {
		for _, path := range []string{"/console/api/flats", "/console/api/approvals/" + id + "/approve"} {
			method := "GET"
			if strings.HasSuffix(path, "/approve") {
				method = "POST"
			}
			if code, body := e.console(t, method, path, auth, ""); code != 403 || body["category"] != "forbidden" || body["error"] != "A client token never opens the console API." {
				t.Errorf("%s %s with %.20q: %d %s", method, path, auth, code, body["raw"])
			}
		}
	}
	// An empty Authorization header carries the header too.
	if code, body := e.console(t, "GET", "/console/api/flats", "", "", "Authorization", ""); code != 403 || body["error"] != "A client token never opens the console API." {
		t.Errorf("an empty Authorization header: %d %s", code, body["raw"])
	}
	if code, body := e.console(t, "GET", "/console/api/flats", "Bearer "+agent, "", "X-Flats-Console", "0"); code != 403 || !strings.Contains(body["error"].(string), "only accept requests from the Flats web console") {
		t.Errorf("the guard first: %d %s", code, body["raw"])
	}
	if a, err := e.svc.GetApproval(t.Context(), id); err != nil || a.Status != "pending" {
		t.Errorf("the approval: %+v %v", a, err)
	}
	code, body := e.console(t, "POST", "/console/api/flats/site/signin", "", `{"provider":"credential","allow":["guest"]}`)
	if approval, _ := body["approval"].(map[string]any); code != 202 || approval["requested_by"] != "console" {
		t.Errorf("a sign-in request of the console: %d %s", code, body["raw"])
	}
}

// A client token never calls a host-local operation, also on the loopback with the CLI header; a loopback request
// without a credential keeps its rule of today, and the local credential calls each (rules 40, 51 and 54).
func TestHostLocalOperationsRefuseTokens(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t, nil)
	agent := e.token(t, "ci", "agent", "")
	if code, _, body := e.call(t, "POST", "/api/flats", "", `{"slug":"site"}`); code != 201 {
		t.Fatalf("create: %d %s", code, body["raw"])
	}
	ops := []struct{ method, path, body string }{
		{"PUT", "/api/flats/site/secrets/API_KEY", `{"value":"v"}`},
		{"DELETE", "/api/flats/site/secrets/API_KEY", ""},
		{"PUT", "/api/flats/site/network", `{"origins":[]}`},
		{"GET", "/api/flats/site/signin", ""},
		{"POST", "/api/flats/site/signin", `{}`},
		{"POST", "/api/flats/site/signin/revoke", ""},
		{"PUT", "/api/flats/site/signin/secret", `{"value":"v","issuer":"https://idp.example.com","client_id":"flats"}`},
		{"DELETE", "/api/flats/site/signin/secret", ""},
	}
	for _, op := range ops {
		if code, _, body := e.call(t, op.method, op.path, agent, op.body); code != 403 {
			t.Errorf("%s %s with a token: %d %s", op.method, op.path, code, body["raw"])
		}
	}
	for _, cred := range []string{"", e.cred} {
		for _, op := range ops {
			if code, _, body := e.call(t, op.method, op.path, cred, op.body); code == 403 {
				t.Errorf("%s %s with %.12q: %d %s", op.method, op.path, cred, code, body["raw"])
			}
		}
	}
	// The secret rows name the host CLI for the local credential, and no one for a request without a credential.
	rd, err := store.OpenAuditReader(filepath.Join(e.dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	rows, err := rd.List(t.Context(), store.AuditQuery{}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		if strings.HasPrefix(r.Kind, "secret.") {
			got = append(got, r.Kind+" "+r.Via+" "+r.Actor)
		}
	}
	// Each credential sets and removes a secret value and the client secret of sign-in.
	open, host := "secret.set cli ,secret.delete cli ,", "secret.set cli the host CLI,secret.delete cli the host CLI"
	if want := open + open + host + "," + host; strings.Join(got, ",") != want {
		t.Errorf("rows = %s\nwant %s", strings.Join(got, ","), want)
	}
}
