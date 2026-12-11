package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/cli"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/ostest"
	"github.com/gosuda/flats/internal/store"
)

// The host writes a new local credential at each start, with the port as bound, and removes it at Close
// (docs/spec/built-in-auth.md, rule 48).
func TestHostWritesTheLocalCredential(t *testing.T) {
	dir := t.TempDir()
	config := initConfig(t, dir)
	path := filepath.Join(dir, core.LocalCredentialFile)
	start := func() (*Host, string) {
		t.Helper()
		h, err := Start(context.Background(), configModeOptions(config))
		if err != nil {
			t.Fatal(err)
		}
		value, port, err := core.ReadLocalCredential(dir)
		if err != nil {
			t.Fatal(err)
		}
		if want := h.Addr()[strings.LastIndex(h.Addr(), ":")+1:]; strconv.Itoa(port) != want {
			t.Errorf("the credential names port %d; the host listens on %s", port, h.Addr())
		}
		if fi, err := os.Stat(path); err != nil || ostest.WrongMode(fi, 0o600) {
			t.Errorf("the credential file: %v %v", fi, err)
		}
		return h, value
	}
	h, first := start()
	status := func(cred string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, "http://"+h.Addr()+"/api/auth", nil)
		if cred != "" {
			req.Header.Set("Authorization", "Bearer "+cred)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := status(first); got != http.StatusOK {
		t.Errorf("GET /api/auth with the local credential: %d", got)
	}
	if got := status(""); got != http.StatusUnauthorized {
		t.Errorf("GET /api/auth without a credential: %d", got)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the credential is left after Close: %v", err)
	}

	h, second := start()
	if second == first {
		t.Error("a new start wrote the same credential")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	// A credential that cannot be written stops the start and names its path.
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if h, err := Start(context.Background(), configModeOptions(config)); err == nil || !strings.Contains(err.Error(), path) {
		if h != nil {
			h.Close()
		}
		t.Fatalf("start with a directory at the credential path: %v", err)
	}
}

// `flats key` lists console-oidc and refuses to set or remove it (rule 15).
func TestKeyCommandRefusesConsoleOIDC(t *testing.T) {
	dir := t.TempDir()
	config := initConfig(t, dir)
	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := KeyCommand(context.Background(), append(args, "--config", config), strings.NewReader(stdin), &out)
		return out.String(), err
	}
	for _, sub := range []string{"set", "rm"} {
		_, err := run("value\n", sub, core.HostKeyConsoleOIDC)
		if exitCode(err) != 2 || !strings.Contains(err.Error(), "flats auth oidc secret "+sub) {
			t.Errorf("key %s console-oidc: %v", sub, err)
		}
	}
	if out, err := run("", "ls"); err != nil || !strings.Contains(out, "console-oidc   none\n") {
		t.Fatalf("ls: %q %v", out, err)
	}
	st, err := store.Open(filepath.Join(dir, "flats.db"))
	if err != nil {
		t.Fatal(err)
	}
	k := store.HostKey{ID: core.HostKeyConsoleOIDC, Nonce: []byte("n"), Ciphertext: []byte("c"), Source: core.KeySourceCLI, UpdatedAt: time.Now()}
	err = st.PutHostKey(context.Background(), k, store.Audit{})
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run("", "ls"); err != nil || !strings.Contains(out, "console-oidc   set (from cli") {
		t.Fatalf("ls with a value: %q %v", out, err)
	}
}

// The CLI finds the local credential through --config and works against a running host (rules 16, 38 and 50).
func TestHostCommandsThroughTheCLI(t *testing.T) {
	dir := t.TempDir()
	config := initConfig(t, dir)
	h, err := Start(context.Background(), configModeOptions(config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	old := cli.DataDir
	cli.DataDir = DataDirOf
	t.Cleanup(func() { cli.DataDir = old })
	run := func(args ...string) (string, string, int) {
		var out, errb bytes.Buffer
		env := cli.Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Home: t.TempDir(), ConfigDir: t.TempDir(),
			Getenv: func(k string) string {
				if k == "FLATS_URL" {
					return "http://" + h.Addr()
				}
				return ""
			}}
		code := cli.Run(context.Background(), append(args, "--config", config), env)
		return out.String(), errb.String(), code
	}
	value, stderr, code := run("token", "create", "ci", "--scope", "read")
	if code != 0 || !strings.HasPrefix(value, core.ClientTokenPrefix) {
		t.Fatalf("token create: %d %q %s", code, value, stderr)
	}
	if out, stderr, code := run("token", "ls"); code != 0 || !strings.Contains(out, "ci") || strings.Contains(out, strings.TrimSpace(value)) {
		t.Fatalf("token ls: %d %s %s", code, out, stderr)
	}
	if out, stderr, code := run("auth", "status"); code != 0 || !strings.Contains(out, "Console sign-in: off") || !strings.Contains(out, "Client tokens: 1") {
		t.Fatalf("auth status: %d %s %s", code, out, stderr)
	}
}

// A host command through a real reverse proxy on loopback (rule 1). Through a declared external origin the request is
// remote, and so is one from an undeclared proxy that sends X-Forwarded-For. Each gets 403 before the credential check.
// An undeclared proxy that sends a loopback Host and no forwarding header cannot be told from a local client, so its
// request passes with the local credential; the spec states this limit (decision 7).
func TestHostCommandsThroughAReverseProxy(t *testing.T) {
	dir := t.TempDir()
	h, client := consoleHostWith(t, dir, nil)
	if _, err := h.Svc.UpdateSettings(context.Background(), map[string]string{core.SetExternalOrigins: "https://flats.example.org"}); err != nil {
		t.Fatal(err)
	}
	cred, _, err := core.ReadLocalCredential(dir)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse("http://" + h.Addr())
	proxy := func(edit func(*httputil.ProxyRequest)) string {
		srv := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target) // a Rewrite proxy sends no forwarding header of its own
			edit(r)
		}})
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, c := range []struct {
		what, base string
		code       int
	}{
		{"the loopback listener", "http://" + h.Addr(), http.StatusOK},
		{"a declared external origin through the proxy", proxy(func(r *httputil.ProxyRequest) { r.Out.Host = "flats.example.org" }),
			http.StatusForbidden},
		{"an undeclared proxy that sends X-Forwarded-For", proxy(func(r *httputil.ProxyRequest) {
			r.Out.Header.Set("X-Forwarded-For", "127.0.0.1")
		}), http.StatusForbidden},
		{"an undeclared proxy with a loopback Host and no forwarding header", proxy(func(*httputil.ProxyRequest) {}), http.StatusOK},
	} {
		req, _ := http.NewRequest(http.MethodGet, c.base+"/api/auth", nil)
		req.Header.Set("Authorization", "Bearer "+cred)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.code || (c.code == http.StatusForbidden && !strings.Contains(string(body), "only on the Flats host")) {
			t.Errorf("%s: %d %s", c.what, resp.StatusCode, body)
		}
	}
}
