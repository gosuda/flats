package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/metrics"
)

// A client token through a real reverse proxy on the loopback, declared as an external origin: /api, /mcp and /metrics
// take it and record its use as external, refuse a credential that is not valid with 401 and the local credential with
// 403, keep the host-local operations from it, and still serve a request without a credential. A read token scrapes
// /metrics. A cookie that holds a token value authenticates nothing. No path serves OAuth metadata (rules 6, 8, 9, 40,
// 43, 44, 47, 49, 54 and 66).
func TestTokensThroughAReverseProxy(t *testing.T) {
	h, client := metricsHost(t, map[string]string{"metrics.enabled": "true", "metrics.expose_on": "localhost,external"})
	ctx := context.Background()
	if _, err := h.Svc.UpdateSettings(ctx, map[string]string{core.SetExternalOrigins: "https://flats.example.org"}); err != nil {
		t.Fatal(err)
	}
	cred, _, err := core.ReadLocalCredential(h.credDir)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := h.Svc.CreateClientToken(ctx, core.TokenRequest{Name: "ci", Scope: "agent"}, core.ViaCLI)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Svc.CreateFlat(ctx, "site", "", core.ViaCLI); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse("http://" + h.Addr())
	srv := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = "flats.example.org"
	}})
	t.Cleanup(srv.Close)
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw","version":"0"}}}`
	send := func(base, method, path, auth, body string, hdr ...string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("X-Flats-Client", "cli")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(raw)
	}
	token, bad, local := "Bearer "+tok.Value, "Bearer flats_tk_unknown", "Bearer "+cred
	for _, c := range []struct {
		method, path, body string
		ok                 string // a part of the answer with a valid token or without a credential
	}{
		{"GET", "/api/flats", "", `"slug": "site"`},
		{"POST", "/mcp", initialize, `"serverInfo"`},
		{"GET", "/metrics", "", "flats_build_info"},
	} {
		for _, auth := range []string{token, ""} {
			if code, _, body := send(srv.URL, c.method, c.path, auth, c.body); code != 200 || !strings.Contains(body, c.ok) {
				t.Errorf("%s %s with %.16q: %d %.300s", c.method, c.path, auth, code, body)
			}
		}
		if code, _, body := send(srv.URL, c.method, c.path, "", c.body, "Cookie", "flats_session=flats_tk_unknown"); code != 200 || !strings.Contains(body, c.ok) {
			t.Errorf("%s %s with a cookie: %d %.300s", c.method, c.path, code, body)
		}
		code, hdr, body := send(srv.URL, c.method, c.path, bad, c.body)
		if code != 401 || hdr.Get("WWW-Authenticate") != `Bearer realm="flats", error="invalid_token"` || !strings.Contains(body, `"unauthenticated"`) {
			t.Errorf("%s %s with an unknown token: %d %v %s", c.method, c.path, code, hdr, body)
		}
		if code, _, body := send(srv.URL, c.method, c.path, local, c.body); code != 403 || !strings.Contains(body, `"forbidden"`) {
			t.Errorf("%s %s with the local credential: %d %s", c.method, c.path, code, body)
		}
	}
	if code, _, body := send(srv.URL, "PUT", "/api/flats/site/secrets/API_KEY", token, `{"value":"v"}`); code != 403 {
		t.Errorf("a secret with a token: %d %s", code, body)
	}
	list, err := h.Svc.ListClientTokens(ctx)
	if err != nil || len(list) != 1 || list[0].LastUsedAt == nil || list[0].LastUsedFrom != "external" {
		t.Errorf("last use: %+v %v", list, err)
	}
	reader, err := h.Svc.CreateClientToken(ctx, core.TokenRequest{Name: "reader", Scope: "read"}, core.ViaCLI)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, body := send(srv.URL, "GET", "/metrics", "Bearer "+reader.Value, ""); code != 200 || !strings.Contains(body, "flats_build_info") {
		t.Errorf("GET /metrics with a read token: %d %.300s", code, body)
	}
	for _, base := range []string{"http://" + h.Addr(), srv.URL} {
		for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/mcp"} {
			if code, _, body := send(base, "GET", path, "", ""); code != 404 {
				t.Errorf("%s%s: %d %.200s", base, path, code, body)
			}
		}
	}
}

// /metrics answers 404 where metrics.expose_on does not expose it, before it looks at a credential (rule 6).
func TestMetricsExposureBeforeTheCredential(t *testing.T) {
	m := metrics.New(metrics.Options{})
	defer m.Close()
	for _, cfg := range []config.MetricsConfig{{Enabled: false, ExposeOn: []string{"localhost"}}, {Enabled: true, ExposeOn: []string{"external"}}} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7878/metrics", nil)
		req.Header.Set("Authorization", "Bearer abc")
		rec := httptest.NewRecorder()
		metricsHandler(m.Handler(), cfg, nil, "").ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%+v: %d %s", cfg, rec.Code, rec.Body)
		}
	}
}

// /metrics on the open loopback, the plain listener with metrics.expose_on localhost: no credential and a token of
// either scope get the metrics, a malformed, an unknown and a revoked credential get one 401 with the challenge, and
// the local credential gets 403. A cross-site GET or HEAD with a credential that is not valid gets the guard's 403
// (rules 6, 9, 40, 49, 66 and 67).
func TestMetricsCredentialOnTheOpenLoopback(t *testing.T) {
	h, client := metricsHost(t, map[string]string{"metrics.enabled": "true", "metrics.expose_on": "localhost"})
	ctx := context.Background()
	cred, _, err := core.ReadLocalCredential(h.credDir)
	if err != nil {
		t.Fatal(err)
	}
	bearer := map[string]string{}
	for name, scope := range map[string]string{"ci": "agent", "reader": "read", "gone": "agent"} {
		tok, err := h.Svc.CreateClientToken(ctx, core.TokenRequest{Name: name, Scope: scope}, core.ViaCLI)
		if err != nil {
			t.Fatal(err)
		}
		bearer[name] = "Bearer " + tok.Value
	}
	if _, err := h.Svc.RevokeClientToken(ctx, "gone", core.ViaCLI); err != nil {
		t.Fatal(err)
	}
	get := func(method, auth string, hdr ...string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(method, "http://"+h.Addr()+"/metrics", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(raw)
	}
	for _, c := range []struct{ name, auth string }{{"no credential", ""}, {"an agent token", bearer["ci"]}, {"a read token", bearer["reader"]}} {
		if code, _, body := get("GET", c.auth); code != 200 || !strings.Contains(body, "flats_build_info") {
			t.Errorf("%s: %d %.300s", c.name, code, body)
		}
	}
	var bodies []string
	for _, c := range []struct{ name, auth string }{
		{"a malformed credential", "Basic YTpi"}, {"an unknown token", "Bearer flats_tk_unknown"}, {"a revoked token", bearer["gone"]},
	} {
		code, hdr, body := get("GET", c.auth)
		if code != 401 || hdr.Get("WWW-Authenticate") != `Bearer realm="flats", error="invalid_token"` || !strings.Contains(body, `"unauthenticated"`) {
			t.Errorf("%s: %d %v %.300s", c.name, code, hdr, body)
		}
		bodies = append(bodies, body)
		for _, method := range []string{"GET", "HEAD"} {
			code, hdr, body := get(method, c.auth, "Sec-Fetch-Site", "cross-site")
			if code != 403 || hdr.Get("WWW-Authenticate") != "" || (method == "GET" && !strings.Contains(body, "cross-site")) {
				t.Errorf("cross-site %s with %s: %d %v %.300s", method, c.name, code, hdr, body)
			}
		}
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("the answers differ:\n%s\n%s", bodies[0], b)
		}
	}
	if code, _, body := get("GET", "Bearer "+cred); code != 403 || !strings.Contains(body, `"forbidden"`) {
		t.Errorf("the local credential: %d %.300s", code, body)
	}
}
