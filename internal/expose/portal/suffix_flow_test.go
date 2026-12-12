package portal_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/portal-tunnel/v2/sdk"

	"github.com/gosuda/flats/internal/expose/portal"
)

// docs/spec/portal-name-suffix.md, C9 (rule 19), on a host with the provider manager and the core service: with the
// name suffix on and oidc sign-in on, the sign-in view shows the host names that a relay reports for the name with the
// suffix, with one callback URL for each, and a visitor signs in on such a host name. The relay status is set by the
// test from the name that the backend registered.
func TestNameSuffixSignInHostsAndCallbackURLs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	h := startHostWith(t, dir, func(c *portal.Config) { c.NameSuffix = true })
	idp := portal.NewTestIdP(t, "flats-app")
	deployServer(t, h, "app")
	writeSignIn(t, dir, "app", "oidc", idp.URL, "flats-app", "ann@example.com")
	publicOnPortal(t, h, "app")

	exp := h.px.Last(t)
	suffix, err := os.ReadFile(filepath.Join(dir, "portal", "app.suffix"))
	if err != nil {
		t.Fatal(err)
	}
	name := exp.Name()
	if name != "app-"+strings.TrimSuffix(string(suffix), "\n") || len(name) != len("app")+9 {
		t.Fatalf("registered %q with the suffix file %q", name, suffix)
	}
	canonical, alias := name+"-0xabc.relay.test", name+".relay.test"
	exp.SetRelays(sdk.RelayStatus{RelayURL: "https://relay.test", PublicURL: "https://" + canonical, AliasURL: "https://" + alias, State: sdk.RelayReady})

	hosts := []string{canonical, alias}
	if got := h.svc.SignInHosts("app"); !slices.Equal(got, hosts) {
		t.Fatalf("SignInHosts = %q, want %q", got, hosts)
	}
	v, err := h.svc.GetSignIn(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	callbacks := []string{"https://" + canonical + "/_portal/auth/callback", "https://" + alias + "/_portal/auth/callback"}
	if !slices.Equal(v.CallbackURLs, callbacks) {
		t.Fatalf("callback URLs = %q, want %q", v.CallbackURLs, callbacks)
	}
	// The gate accepts both host names: a sign-in on each reaches the flat.
	for _, host := range hosts {
		ann := portal.NewTestVisitor(exp.Addr(), host)
		ann.OIDCLogin(t, idp, "ann-1", "ann@example.com")
		if code, body := ann.Get(t, "/headers", nil); code != http.StatusOK || !strings.Contains(body, "ann@example.com") {
			t.Fatalf("after the sign-in on %s the flat answered %d %s", host, code, body)
		}
	}
}
