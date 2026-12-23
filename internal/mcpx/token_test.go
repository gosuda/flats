package mcpx

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gosuda/flats/internal/core"
)

// writeTools are the tools that rule 41 of docs/spec/built-in-auth.md leaves out of the read tools: each changes a
// flat, a draft, a setting or an approval, or opens a preview route. With readTools they name every tool of the server.
var writeTools = []string{
	"create_flat", "save_draft", "save_draft_from_dir", "save_page", "save_document", "save_design", "update_document",
	"update_board", "import_board", "update_notebook", "update_sheet", "create_version", "delete_version", "deploy",
	"rollback", "pin_revision", "rollback_revision", "open_preview", "set_visibility", "delete_flat", "set_env",
	"delete_env", "approve_request", "reject_request",
}

// credentialServers serves the MCP handler of e.svc with a local credential: local on the loopback, remote as a peer
// at another address.
func credentialServers(t *testing.T, e *env) (local, remote, cred string) {
	t.Helper()
	cred = core.LocalCredentialPrefix + strings.Repeat("B", 43)
	h := Handler(e.svc, Options{Version: "test", LocalCredential: cred})
	localSrv := httptest.NewServer(h)
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "203.0.113.9:41641"
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(localSrv.Close)
	t.Cleanup(remoteSrv.Close)
	return localSrv.URL, remoteSrv.URL, cred
}

// clientToken makes a client token as `flats token create` does and returns its value.
func clientToken(t *testing.T, e *env, name, scope string) string {
	t.Helper()
	tok, err := e.svc.CreateClientToken(context.Background(), core.TokenRequest{Name: name, Scope: scope}, core.ViaCLI)
	if err != nil {
		t.Fatal(err)
	}
	return tok.Value
}

// bearing returns a token value that a test may change between requests.
func bearing(value string) *atomic.Pointer[string] {
	p := new(atomic.Pointer[string])
	p.Store(&value)
	return p
}

// sends sets Authorization: Bearer with the value that p holds at each request.
func sends(p *atomic.Pointer[string]) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+*p.Load()) }
}

// The server of a read token lists the read tools of rule 41 and nothing else, with Autopilot on too; a call of
// another tool fails with forbidden and names the scope; its instructions say that it can only read; the resources
// stay. The scope is that of each request, so a session that changes its token gets the server of the new one (rules
// 40 and 41).
func TestReadTokenServer(t *testing.T) {
	stubHostAddrs(t)
	e := newEnv(t)
	local, _, _ := credentialServers(t, e)
	setAutopilot(t, e, "", core.OpDeleteFlat)
	reader, agent := clientToken(t, e, "reader", "read"), clientToken(t, e, "ci", "agent")

	all := toolNames(t, connectWith(t, local, sends(bearing(agent))))
	for _, name := range all {
		if slices.Contains(readTools, name) == slices.Contains(writeTools, name) {
			t.Errorf("rule 41 does not classify %s once", name)
		}
	}
	for _, name := range append(slices.Clone(readTools), writeTools...) {
		if !slices.Contains(all, name) {
			t.Errorf("%s is not a tool of the server", name)
		}
	}

	b := bearing(reader)
	rs := connectWith(t, local, sends(b))
	names := toolNames(t, rs)
	want := slices.Clone(readTools)
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("read tools = %v\nwant %v", names, want)
	}
	ins := rs.InitializeResult().Instructions
	if !strings.Contains(ins, "This client token has the read scope: it can only read.") || strings.Contains(ins, "approve_request") || strings.Contains(ins, "approval_url") {
		t.Errorf("read instructions: %s", ins)
	}
	if text, failed := call(t, rs, "list_flats", map[string]any{}, nil); failed {
		t.Errorf("list_flats: %s", text)
	}
	if res, err := rs.ListResources(context.Background(), nil); err != nil || len(res.Resources) == 0 {
		t.Errorf("resources: %v %v", res, err)
	}
	for _, tool := range writeTools {
		text, failed := call(t, rs, tool, map[string]any{"slug": "by-reader", "id": "apr-x", "agent": "bot"}, nil)
		if !failed || !strings.Contains(text, `"category":"forbidden"`) || !strings.Contains(text, "This token has the read scope") {
			t.Errorf("%s with a read token: %s", tool, text)
		}
	}
	if _, err := e.svc.GetFlat(context.Background(), "by-reader"); err == nil {
		t.Error("a read token created a flat")
	}

	// The same session with an agent token gets the full server, and with the read token again the read server.
	b.Store(&agent)
	if names := toolNames(t, rs); !slices.Contains(names, "create_flat") || !slices.Contains(names, "approve_request") {
		t.Errorf("agent tools after the read token: %v", names)
	}
	b.Store(&reader)
	if text, failed := call(t, rs, "create_flat", map[string]any{"slug": "mixed"}, nil); !failed || !strings.Contains(text, "read scope") {
		t.Errorf("create_flat with the read token again: %s", text)
	}
	as := connectWith(t, local, sends(bearing(agent)))
	if text, failed := call(t, as, "create_flat", map[string]any{"slug": "by-agent"}, nil); failed {
		t.Errorf("create_flat with an agent token: %s", text)
	}
}

// /mcp answers every credential that is not valid with the 401 of rule 66, a token revoked after it worked too, and the
// local credential with 403; a request without a credential works as before (rules 9, 46, 49, 66 and 67).
func TestCredentialOnMCP(t *testing.T) {
	e := newEnv(t)
	local, remote, cred := credentialServers(t, e)
	agent := clientToken(t, e, "ci", "agent")
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw","version":"0"}}}`
	post := func(base, auth string) (int, http.Header, map[string]any) {
		t.Helper()
		r, _ := http.NewRequest("POST", base, strings.NewReader(initialize))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%d %q", res.StatusCode, raw)
		}
		out["raw"] = string(raw)
		return res.StatusCode, res.Header, out
	}
	for _, base := range []string{local, remote} {
		for _, auth := range []string{"", "Bearer " + agent} {
			if code, _, body := post(base, auth); code != 200 || body["result"] == nil {
				t.Errorf("%s with %.16q: %d %s", base, auth, code, body["raw"])
			}
		}
		for _, auth := range []string{"Bearer flats_tk_unknown", "Bearer " + agent[:len(agent)-1], "Bearer abc", "Basic YTpi"} {
			code, h, body := post(base, auth)
			if code != 401 || h.Get("WWW-Authenticate") != `Bearer realm="flats", error="invalid_token"` || body["category"] != "unauthenticated" ||
				!strings.Contains(body["raw"].(string), "flats token create NAME --scope agent") {
				t.Errorf("%s with %.16q: %d %v %s", base, auth, code, h, body["raw"])
			}
		}
		code, _, body := post(base, "Bearer "+cred)
		if code != 403 || body["category"] != "forbidden" || !strings.Contains(body["error"].(string), "/mcp and /metrics take a client token") {
			t.Errorf("%s with the local credential: %d %s", base, code, body["raw"])
		}
	}
	if _, err := e.svc.RevokeClientToken(context.Background(), "ci", core.ViaCLI); err != nil {
		t.Fatal(err)
	}
	if code, h, body := post(local, "Bearer "+agent); code != 401 || h.Get("WWW-Authenticate") != `Bearer realm="flats", error="invalid_token"` ||
		body["category"] != "unauthenticated" {
		t.Errorf("the revoked token at the next request: %d %v %s", code, h, body["raw"])
	}
}

// An Autopilot decision by the token that requested the approval is refused with autopilot_self_decision, also after
// the token was revoked and made again with the same name and when it is repeated; another token decides and is
// recorded; a decision without a token is recorded as before (rules 45, 59 and 61).
func TestAutopilotSelfDecision(t *testing.T) {
	stubHostAddrs(t)
	e := newEnv(t)
	local, _, _ := credentialServers(t, e)
	ctx := context.Background()
	requester := connectWith(t, local, sends(bearing(clientToken(t, e, "a", "agent"))))
	other := connectWith(t, local, sends(bearing(clientToken(t, e, "b", "agent"))))
	request := func(cs *mcp.ClientSession, slug string) string {
		t.Helper()
		if text, failed := call(t, cs, "create_flat", map[string]any{"slug": slug}, nil); failed {
			t.Fatal(text)
		}
		var out ActionOut
		if text, failed := call(t, cs, "delete_flat", map[string]any{"slug": slug}, &out); failed || out.Status != "pending_approval" {
			t.Fatalf("delete request: %s", text)
		}
		return out.ApprovalID
	}
	first := request(requester, "self-1")
	a, err := e.svc.GetApproval(ctx, first)
	if err != nil || a.RequestedBy != "token:a" || a.RequestedTokenID == "" {
		t.Fatalf("requester of %s: %q %q %v", first, a.RequestedBy, a.RequestedTokenID, err)
	}
	setAutopilot(t, e, "", core.OpDeleteFlat)

	refused := func(cs *mcp.ClientSession, what string) {
		t.Helper()
		for _, tool := range []string{"approve_request", "reject_request", "approve_request"} {
			text, failed := call(t, cs, tool, map[string]any{"id": first, "agent": "pr-bot"}, nil)
			if !failed || !strings.Contains(text, `"category":"autopilot_self_decision"`) || !strings.Contains(text, "another agent or the operator") {
				t.Errorf("%s, %s: %s", what, tool, text)
			}
		}
		if a, _ := e.svc.GetApproval(ctx, first); a.Status != "pending" {
			t.Fatalf("%s decided the approval: %+v", what, a)
		}
	}
	refused(requester, "the requesting token")
	if _, err := e.svc.RevokeClientToken(ctx, "a", core.ViaCLI); err != nil {
		t.Fatal(err)
	}
	again := connectWith(t, local, sends(bearing(clientToken(t, e, "a", "agent"))))
	refused(again, "a new token with the name of the revoked one")

	var out ApprovalOut
	if text, failed := call(t, other, "reject_request", map[string]any{"id": first, "agent": "pr-bot"}, &out); failed || out.Status != "rejected" {
		t.Fatalf("another token: %s", text)
	}
	if d, ok := core.ParseAgentDecider(out.DecidedBy); !ok || d.Token != "b" || d.Agent != "pr-bot" || d.Arrival.Network != "local" {
		t.Errorf("decided_by = %q", out.DecidedBy)
	}
	events, err := e.svc.Events(ctx, "self-1", "approval", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, ev := range events {
		texts = append(texts, ev.Message)
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, `rejected by Autopilot (agent "pr-bot" with token "b" via Local)`) || !strings.Contains(joined, `delete requested via mcp with token "a";`) {
		t.Errorf("events:\n%s", joined)
	}

	// Without a token nothing compares the decider with the requester (the open loopback).
	second := request(again, "self-2")
	if text, failed := call(t, e.local, "reject_request", map[string]any{"id": second, "agent": "local-bot"}, &out); failed || out.Status != "rejected" {
		t.Fatalf("without a token: %s", text)
	}
	if d, ok := core.ParseAgentDecider(out.DecidedBy); !ok || d.Token != "" {
		t.Errorf("decided_by without a token = %q", out.DecidedBy)
	}
}

// While Autopilot is on, a token decides an approval that no token requested: one that the local credential requested
// (requested_by cli), one of the console and one of a request without a credential. Rule 61 refuses only the token that
// requested the approval.
func TestTokenDecidesRequestsWithoutAToken(t *testing.T) {
	e := newEnv(t)
	local, _, _ := credentialServers(t, e)
	ctx := context.Background()
	publishedFixture(t, e)
	if _, err := e.svc.CreateFlat(ctx, "by-cli", "", core.ViaCLI); err != nil {
		t.Fatal(err)
	}
	// /api gives the local credential the requester cli, and /console/api gives a console request on the loopback
	// listener the requester console.
	byCLI, err := e.svc.Delete(core.WithRequester(ctx, "cli"), "by-cli", core.ViaCLI, "")
	if err != nil || byCLI.Approval == nil {
		t.Fatalf("delete with the local credential: %+v %v", byCLI, err)
	}
	byConsole, err := e.svc.SetVisibility(core.WithRequester(ctx, "console"), "census", "public", core.ViaConsole, "")
	if err != nil || byConsole.Approval == nil {
		t.Fatalf("visibility from the console: %+v %v", byConsole, err)
	}
	byNone := pendingDelete(t, e, "by-none")
	setAutopilot(t, e, "", core.OpDeleteFlat, core.OpMakePublic)
	ci := connectWith(t, local, sends(bearing(clientToken(t, e, "ci", "agent"))))
	for _, c := range []struct{ name, id, by string }{
		{"the local credential", byCLI.Approval.ID, "cli"},
		{"the console", byConsole.Approval.ID, "console"},
		{"a request without a credential", byNone, ""},
	} {
		if a, err := e.svc.GetApproval(ctx, c.id); err != nil || a.RequestedBy != c.by || a.RequestedTokenID != "" {
			t.Fatalf("requester of %s: %q %q %v", c.name, a.RequestedBy, a.RequestedTokenID, err)
		}
		var out ApprovalOut
		text, failed := call(t, ci, "reject_request", map[string]any{"id": c.id, "agent": "pr-bot"}, &out)
		if d, ok := core.ParseAgentDecider(out.DecidedBy); failed || out.Status != "rejected" || !ok || d.Token != "ci" {
			t.Errorf("a token decides the request of %s: %s", c.name, text)
		}
	}
}

// save_draft_from_dir keeps needing a loopback request: a client token does not open it from another address, a read
// token never calls it, and an agent token on the loopback has the reach of a loopback request without one (rule 54;
// PR2 does not widen F4).
func TestSaveFromDirWithTokens(t *testing.T) {
	e := newEnv(t)
	local, remote, _ := credentialServers(t, e)
	agent, reader := clientToken(t, e, "ci", "agent"), clientToken(t, e, "reader", "read")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<title>dir</title>"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"slug": "from-dir", "dir": dir}
	if text, failed := call(t, connectWith(t, remote, sends(bearing(agent))), "save_draft_from_dir", args, nil); !failed || !strings.Contains(text, "only accepts callers on the Flats host itself") {
		t.Errorf("an agent token from another address: %s", text)
	}
	if text, failed := call(t, connectWith(t, local, sends(bearing(reader))), "save_draft_from_dir", args, nil); !failed || !strings.Contains(text, "read scope") {
		t.Errorf("a read token on the loopback: %s", text)
	}
	if text, failed := call(t, connectWith(t, local, sends(bearing(agent))), "save_draft_from_dir", args, nil); failed {
		t.Errorf("an agent token on the loopback: %s", text)
	}
}
