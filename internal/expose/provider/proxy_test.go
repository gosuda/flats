package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/local"
	"github.com/gosuda/flats/internal/expose/proxy"
)

// proxyFixture is a Manager with a real reverse proxy listener whose
// template a test can change.
type proxyFixture struct {
	m         *Manager
	net       *proxy.Net
	pubNet    *proxy.Net
	mu        sync.Mutex
	templates map[ID]string
}

func (f *proxyFixture) setTemplate(id ID, s string) {
	f.mu.Lock()
	f.templates[id] = s
	f.mu.Unlock()
}

func (f *proxyFixture) current(id ID) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.templates[id]
}

func (f *proxyFixture) parsedFor(id ID) func() config.Template {
	return func() config.Template {
		t, _ := config.ParseTemplate(f.current(id))
		return t
	}
}

func newProxyFixture(t *testing.T, granted ...ID) *proxyFixture {
	t.Helper()
	ln, err := local.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	portalLn, err := local.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { portalLn.Close() })
	f := &proxyFixture{templates: map[ID]string{Proxy: "https://{host}.site.example.org", ProxyPublic: "https://{host}.pub.example.org"}}
	f.net, err = proxy.Listen("127.0.0.1:0", f.parsedFor(Proxy))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.net.Close() })
	f.pubNet, err = proxy.Listen("127.0.0.1:0", f.parsedFor(ProxyPublic))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.pubNet.Close() })
	f.m, err = New(t.TempDir(), Options{Local: ln, Portal: &fakePortal{Public: local.NewPublic(portalLn)},
		Proxies: map[ID]ProxyNet{Proxy: f.net, ProxyPublic: f.pubNet}, ProxyTemplate: f.current, Grants: &File{Permitted: granted}})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// getOn sends a request for host to the given proxy listener as a
// reverse proxy would, and returns the status and body.
func (f *proxyFixture) getOn(t *testing.T, ln *proxy.Net, host string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "http://"+ln.Addr()+"/", nil)
	req.Host = host
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// proxyGet sends a request for host label to the proxy listener as a
// reverse proxy would, and returns the status and body.
func (f *proxyFixture) proxyGet(t *testing.T, label string) (int, string) {
	t.Helper()
	return f.getOn(t, f.net, label+".site.example.org")
}

func (f *proxyFixture) proxyPublicGet(t *testing.T, label string) (int, string) {
	t.Helper()
	return f.getOn(t, f.pubNet, label+".pub.example.org")
}

// marked answers with its name and the provider the request arrived on.
func marked(name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := core.RouteProvider(r.Context())
		w.Write([]byte(name + " via " + string(id)))
	})
}

func endpointOf(res ExposureResult, id ID) (ExposureEndpoint, bool) {
	for _, ep := range res.Endpoints {
		if ep.Provider == id {
			return ep, true
		}
	}
	return ExposureEndpoint{}, false
}

// The Private kind serves a flat's current site, its previews and the
// Private route a Public flat keeps, each with the Private handler.
func TestProxyServesPrivateRoutes(t *testing.T) {
	f := newProxyFixture(t, Proxy, Portal)
	ctx := context.Background()
	priv, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "notes", Host: "notes", Visibility: "private",
		Audience: AudienceCurrent, Handler: marked("notes"), Permitted: []ID{Proxy}})
	if err != nil {
		t.Fatal(err)
	}
	ep, ok := endpointOf(priv, Proxy)
	if !ok || ep.URL != "https://notes.site.example.org" || ep.State != stateReady || ep.Detail != proxy.Detail || !ep.Configured || !ep.Permitted || !ep.Ready {
		t.Fatalf("proxy endpoint: %+v", ep)
	}
	if _, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "notes", Host: "notes-abcdefgh", Visibility: "private",
		Audience: AudienceDraft, Handler: marked("preview"), Ephemeral: true, Permitted: []ID{Proxy}}); err != nil {
		t.Fatalf("preview on proxy: %v", err)
	}
	if _, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "site", Host: "site", Visibility: "public",
		Audience: AudienceCurrent, Handler: marked("public"), PrivateHandler: marked("private"), Permitted: []ID{Proxy, Portal}}); err != nil {
		t.Fatal(err)
	}
	for label, want := range map[string]string{
		"notes":          "notes via proxy",
		"notes-abcdefgh": "preview via proxy",
		"site":           "private via proxy",
	} {
		if code, body := f.proxyGet(t, label); code != 200 || body != want {
			t.Errorf("%s: %d %q, want %q", label, code, body, want)
		}
	}
	// A flat that does not list the provider is not served there.
	if _, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "other", Host: "other", Visibility: "private",
		Audience: AudienceCurrent, Handler: marked("other")}); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.proxyGet(t, "other"); code != http.StatusNotFound {
		t.Errorf("unlisted flat: %d", code)
	}
	st, err := f.m.ExposureStatus(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if ep, ok := endpointOf(st, Proxy); !ok || !ep.Configured || ep.State != stateReady {
		t.Fatalf("status: %+v", st)
	}
	// A template change applies to reported addresses at once.
	f.setTemplate(Proxy, "http://{host}.lan.example:8080")
	st, _ = f.m.ExposureStatus(ctx, "notes")
	if ep, _ := endpointOf(st, Proxy); ep.URL != "http://notes.lan.example:8080" {
		t.Fatalf("after a template change: %+v", ep)
	}
}

// proxy-public serves only a Public flat's current site with the Public
// handler; drafts, previews and private requests are refused.
func TestProxyPublicServesPublicFlatsOnly(t *testing.T) {
	f := newProxyFixture(t, ProxyPublic)
	ctx := context.Background()
	res, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "site", Host: "site", Visibility: "public",
		Audience: AudienceCurrent, Handler: marked("public"), PrivateHandler: marked("private"), Permitted: []ID{ProxyPublic}})
	if err != nil {
		t.Fatal(err)
	}
	if ep, ok := endpointOf(res, ProxyPublic); !ok || ep.URL != "https://site.pub.example.org" || !ep.Ready {
		t.Fatalf("proxy-public endpoint: %+v", res.Endpoints)
	}
	if code, body := f.proxyPublicGet(t, "site"); code != 200 || body != "public via proxy-public" {
		t.Fatalf("public flat: %d %q", code, body)
	}
	for name, req := range map[string]ExposureRequest{
		"private flat": {Slug: "notes", Host: "notes", Visibility: "private", Audience: AudienceCurrent, Permitted: []ID{ProxyPublic}},
		"draft":        {Slug: "site", Host: "site-abcdefgh", Visibility: "private", Audience: AudienceDraft, Ephemeral: true, Permitted: []ID{ProxyPublic}},
		"public preview": {Slug: "site", Host: "site-bcdefghi", Visibility: "public", Audience: AudienceCurrent, Ephemeral: true,
			Permitted: []ID{ProxyPublic}},
	} {
		req.Handler = marked(name)
		if _, err := f.m.ServeExposure(ctx, req); !errors.Is(err, ErrProviderNotPermitted) {
			t.Errorf("%s: %v", name, err)
		}
		if code, _ := f.proxyPublicGet(t, req.Host); code != http.StatusNotFound {
			t.Errorf("%s served: %d", name, code)
		}
	}
	stop, err := f.m.StopPublicRoutes(ctx, "site")
	if err != nil || !slices.Contains(stop.Stopped, ProxyPublic) || len(stop.Unconfirmed) != 0 {
		t.Fatalf("stop public: %+v %v", stop, err)
	}
	if code, _ := f.proxyPublicGet(t, "site"); code != http.StatusNotFound {
		t.Fatalf("after the public stop: %d", code)
	}
	if active, _ := f.m.HasProviderRoute(ctx, "site", ProxyPublic); active {
		t.Fatal("public proxy route still registered")
	}
}

// Each stop removes the matching proxy routes, and the backend can only be
// detached once none is left.
func TestProxyStops(t *testing.T) {
	f := newProxyFixture(t, Proxy)
	ctx := context.Background()
	serve := func(slug, host string, ephemeral bool) {
		t.Helper()
		audience := AudienceCurrent
		if ephemeral {
			audience = AudienceDraft
		}
		if _, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: slug, Host: host, Visibility: "private",
			Audience: audience, Handler: marked(host), Ephemeral: ephemeral, Permitted: []ID{Proxy}}); err != nil {
			t.Fatal(err)
		}
	}
	served := func(host string) bool {
		t.Helper()
		code, _ := f.proxyGet(t, host)
		return code == 200
	}
	serve("notes", "notes", false)
	serve("notes", "notes-abcdefgh", true)
	if err := f.m.StopExposure(ctx, "notes-abcdefgh"); err != nil || served("notes-abcdefgh") || !served("notes") {
		t.Fatalf("StopExposure: %v", err)
	}
	serve("notes", "notes-abcdefgh", true)
	if f.m.DetachProxy(Proxy) {
		t.Fatal("detached under registered routes")
	}
	if err := f.m.StopProviderRoutes(ctx, "notes", Proxy); err != nil || served("notes") || served("notes-abcdefgh") {
		t.Fatalf("StopProviderRoutes: %v", err)
	}
	if active, _ := f.m.HasProviderRoute(ctx, "notes", Proxy); active {
		t.Fatal("proxy route still registered")
	}
	serve("blog", "blog", false)
	serve("blog", "blog-abcdefgh", true)
	if err := f.m.StopSlug(ctx, "blog"); err != nil || served("blog") || served("blog-abcdefgh") {
		t.Fatalf("StopSlug: %v", err)
	}
	if !f.m.DetachProxy(Proxy) {
		t.Fatal("detach refused without routes")
	}
	res, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "notes", Host: "notes", Visibility: "private",
		Audience: AudienceCurrent, Handler: marked("notes"), Permitted: []ID{Proxy}})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("open without a backend: %v", err)
	}
	if ep, _ := endpointOf(res, Proxy); ep.Configured {
		t.Fatalf("detached backend reported configured: %+v", ep)
	}
}

// A backend whose Serve fails reports the error on the route, and nothing
// is registered.
func TestProxyServeErrorIsReported(t *testing.T) {
	ln, err := local.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	m, err := New(t.TempDir(), Options{Local: ln, Proxies: map[ID]ProxyNet{Proxy: brokenProxy{}}, Grants: &File{Permitted: []ID{Proxy}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.ServeExposure(context.Background(), ExposureRequest{Slug: "notes", Host: "notes", Visibility: "private",
		Audience: AudienceCurrent, Handler: marked("notes"), Permitted: []ID{Proxy}})
	if !errors.Is(err, core.ErrProviderNotReady) {
		t.Fatalf("err = %v", err)
	}
	if ep, _ := endpointOf(res, Proxy); ep.State != stateError || ep.Detail != "address already in use" || !ep.Configured {
		t.Fatalf("endpoint: %+v", ep)
	}
	if active, _ := m.HasProviderRoute(context.Background(), "notes", Proxy); active {
		t.Fatal("failed route registered")
	}
}

func TestProxyPrivateServeFailureDoesNotFailPublicOpen(t *testing.T) {
	ln, err := local.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	template, _ := config.ParseTemplate("https://{host}.pub.example.org")
	pubNet, err := proxy.Listen("127.0.0.1:0", func() config.Template { return template })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pubNet.Close() })
	m, err := New(t.TempDir(), Options{Local: ln, Proxies: map[ID]ProxyNet{Proxy: brokenProxy{}, ProxyPublic: pubNet}, Permission: func(_ context.Context, _ string, id ID) (bool, error) { return id == Proxy || id == ProxyPublic, nil }, Grants: &File{Permitted: []ID{Proxy, ProxyPublic}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	ctx := context.Background()
	res, err := m.ServeExposure(ctx, ExposureRequest{Slug: "site", Host: "site", Visibility: "public", Audience: AudienceCurrent, Handler: marked("public"), PrivateHandler: marked("private"), Permitted: []ID{Proxy, ProxyPublic}})
	if err != nil {
		t.Fatalf("public open over failed private proxy: %v", err)
	}
	if ep, ok := endpointOf(res, Proxy); !ok || ep.State != stateError || ep.Detail != "address already in use" {
		t.Fatalf("private proxy endpoint: %+v %v", ep, ok)
	}
	if ep, ok := endpointOf(res, ProxyPublic); !ok || ep.State != stateReady || !ep.Ready || ep.URL != "https://site.pub.example.org" {
		t.Fatalf("public proxy endpoint: %+v %v", ep, ok)
	}
	get := func(host string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+pubNet.Addr()+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(body)
	}
	if code, body := get("site.pub.example.org"); code != 200 || body != "public via proxy-public" {
		t.Fatalf("public route: %d %q", code, body)
	}
	if code, _ := get("site.site.example.org"); code != 404 {
		t.Fatalf("private route on the public listener: %d", code)
	}
	if _, err := m.ServeExposure(ctx, ExposureRequest{Slug: "notes", Host: "notes", Visibility: "private", Audience: AudienceCurrent, Handler: marked("notes"), Permitted: []ID{Proxy}}); !errors.Is(err, core.ErrProviderNotReady) {
		t.Fatalf("private-only open over failed private proxy: %v", err)
	}
}

type brokenProxy struct{}

func (brokenProxy) Serve(context.Context, string, http.Handler) (string, error) {
	return "", errors.New("address already in use")
}
func (brokenProxy) Stop(string) error      { return nil }
func (brokenProxy) URL(string) string      { return "" }
func (brokenProxy) Status() core.NetStatus { return core.NetStatus{Kind: proxy.Kind} }
func (brokenProxy) Close() error           { return nil }

// The approval policy names the granted proxy kind and its template, and
// is unchanged for hosts without a proxy provider.
func TestProxyPolicyToken(t *testing.T) {
	ln, err := local.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ctx := context.Background()
	privateTemplate := "https://{host}.site.example.org"
	publicTemplate := "https://{host}.pub.example.org"
	token := func(opts Options, granted ...ID) string {
		t.Helper()
		opts.Local, opts.Grants = ln, &File{Permitted: granted}
		m, err := New(t.TempDir(), opts)
		if err != nil {
			t.Fatal(err)
		}
		tok, err := m.ExposurePolicy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	withProxy := Options{Proxies: map[ID]ProxyNet{Proxy: brokenProxy{}, ProxyPublic: brokenProxy{}}, ProxyTemplate: func(id ID) string {
		if id == ProxyPublic {
			return publicTemplate
		}
		return privateTemplate
	}}
	if token(Options{}, Portal) != token(withProxy, Portal) {
		t.Fatal("a proxy template changed the token of a host without a proxy provider")
	}
	private := token(withProxy, Proxy)
	public := token(withProxy, ProxyPublic)
	if private == public {
		t.Fatal("the token does not name the proxy kind")
	}
	privateTemplate = "https://{host}.other.example.org"
	if token(withProxy, Proxy) == private {
		t.Fatal("a private template change kept the private token")
	}
	if token(withProxy, ProxyPublic) != public {
		t.Fatal("a private template change changed the public token")
	}
	privateTemplate = "https://{host}.site.example.org"
	if token(withProxy, Proxy) != private {
		t.Fatal("the private token is not stable")
	}
	publicTemplate = "https://{host}.other.example.org"
	if token(withProxy, ProxyPublic) == public {
		t.Fatal("a public template change kept the public token")
	}
	if token(withProxy, Proxy) != private {
		t.Fatal("a public template change changed the private token")
	}
	publicTemplate = "https://{host}.pub.example.org"
	if token(withProxy, ProxyPublic) != public {
		t.Fatal("the public token is not stable")
	}
	both := token(withProxy, Proxy, ProxyPublic)
	privateTemplate = "https://{host}.other.example.org"
	if token(withProxy, Proxy, ProxyPublic) == both {
		t.Fatal("a private template change kept the combined token")
	}
	privateTemplate = "https://{host}.site.example.org"
	publicTemplate = "https://{host}.other.example.org"
	if token(withProxy, Proxy, ProxyPublic) == both {
		t.Fatal("a public template change kept the combined token")
	}
	publicTemplate = "https://{host}.pub.example.org"
	if token(withProxy, Proxy, ProxyPublic) != both {
		t.Fatal("the combined token is not stable")
	}
}

// Both kinds serve the same slug at once, each on its own listener with its
// own handler; stopping or detaching one kind leaves the other serving.
func TestProxyBothKindsServeSameSlugIndependently(t *testing.T) {
	f := newProxyFixture(t, Proxy, ProxyPublic)
	ctx := context.Background()
	res, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "site", Host: "site", Visibility: "public",
		Audience: AudienceCurrent, Handler: marked("public"), PrivateHandler: marked("private"), Permitted: []ID{Proxy, ProxyPublic}})
	if err != nil {
		t.Fatal(err)
	}
	if ep, ok := endpointOf(res, Proxy); !ok || ep.URL != "https://site.site.example.org" || !ep.Ready {
		t.Fatalf("proxy endpoint: %+v", res.Endpoints)
	}
	if ep, ok := endpointOf(res, ProxyPublic); !ok || ep.URL != "https://site.pub.example.org" || !ep.Ready {
		t.Fatalf("proxy-public endpoint: %+v", res.Endpoints)
	}
	if code, body := f.proxyGet(t, "site"); code != 200 || body != "private via proxy" {
		t.Fatalf("private listener: %d %q", code, body)
	}
	if code, body := f.proxyPublicGet(t, "site"); code != 200 || body != "public via proxy-public" {
		t.Fatalf("public listener: %d %q", code, body)
	}
	if code, _ := f.getOn(t, f.net, "site.pub.example.org"); code != http.StatusNotFound {
		t.Fatalf("public host on the private listener: %d", code)
	}
	if code, _ := f.getOn(t, f.pubNet, "site.site.example.org"); code != http.StatusNotFound {
		t.Fatalf("private host on the public listener: %d", code)
	}
	f.setTemplate(Proxy, "http://{host}.lan.example:8080")
	st, err := f.m.ExposureStatus(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	if ep, _ := endpointOf(st, Proxy); ep.URL != "http://site.lan.example:8080" {
		t.Fatalf("refreshed private endpoint: %+v", ep)
	}
	if ep, _ := endpointOf(st, ProxyPublic); ep.URL != "https://site.pub.example.org" {
		t.Fatalf("refreshed public endpoint: %+v", ep)
	}
	f.setTemplate(Proxy, "https://{host}.site.example.org")
	if _, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "site", Host: "site", Visibility: "private",
		Audience: AudienceCurrent, Handler: marked("replaced"), Permitted: []ID{Proxy}}); err != nil {
		t.Fatal(err)
	}
	if code, body := f.proxyGet(t, "site"); code != 200 || body != "replaced via proxy" {
		t.Fatalf("replaced private handler: %d %q", code, body)
	}
	if code, body := f.proxyPublicGet(t, "site"); code != 200 || body != "public via proxy-public" {
		t.Fatalf("public handler after the private replacement: %d %q", code, body)
	}
	stop, err := f.m.StopPublicRoutes(ctx, "site")
	if err != nil || !slices.Contains(stop.Stopped, ProxyPublic) || slices.Contains(stop.Stopped, Proxy) || len(stop.Unconfirmed) != 0 {
		t.Fatalf("stop public: %+v %v", stop, err)
	}
	if code, _ := f.proxyPublicGet(t, "site"); code != http.StatusNotFound {
		t.Fatalf("public listener after the public stop: %d", code)
	}
	if code, body := f.proxyGet(t, "site"); code != 200 || body != "replaced via proxy" {
		t.Fatalf("retained private route after the public stop: %d %q", code, body)
	}
	if !f.m.DetachProxy(ProxyPublic) {
		t.Fatal("public backend did not detach after its stop")
	}
	if f.m.DetachProxy(Proxy) {
		t.Fatal("private backend detached under its route")
	}
	if code, _ := f.proxyGet(t, "site"); code != 200 {
		t.Fatalf("private listener after the refused detach: %d", code)
	}
	if err := f.m.StopProviderRoutes(ctx, "site", Proxy); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.proxyGet(t, "site"); code != http.StatusNotFound {
		t.Fatalf("private listener after the private withdrawal: %d", code)
	}
	f.m.AttachProxy(ProxyPublic, f.pubNet)
	if _, err := f.m.ServeExposure(ctx, ExposureRequest{Slug: "site", Host: "site", Visibility: "public",
		Audience: AudienceCurrent, Handler: marked("public"), Permitted: []ID{ProxyPublic}}); err != nil {
		t.Fatal(err)
	}
	if code, body := f.proxyPublicGet(t, "site"); code != 200 || body != "public via proxy-public" {
		t.Fatalf("public listener after reattach: %d %q", code, body)
	}
	if err := f.m.Close(); err != nil {
		t.Fatal(err)
	}
	if active, _ := f.m.HasProviderRoute(ctx, "site", ProxyPublic); active {
		t.Fatal("public route still registered after Close")
	}
	if !f.m.DetachProxy(ProxyPublic) || !f.m.DetachProxy(Proxy) {
		t.Fatal("detach refused after Close")
	}
}

// A kind with no backend of its own is not configured; the other kind's
// listener is never substituted for it.
func TestProxyBackendDoesNotSubstituteBetweenKinds(t *testing.T) {
	for _, c := range []struct{ attached, wanted ID }{
		{Proxy, ProxyPublic},
		{ProxyPublic, Proxy},
	} {
		t.Run(string(c.attached)+" backend, "+string(c.wanted)+" wanted", func(t *testing.T) {
			ln, err := local.Listen("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
			pn, err := proxy.Listen("127.0.0.1:0", func() config.Template {
				tmpl, _ := config.ParseTemplate("https://{host}.site.example.org")
				return tmpl
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { pn.Close() })
			m, err := New(t.TempDir(), Options{Local: ln, Proxies: map[ID]ProxyNet{c.attached: pn},
				Grants: &File{Permitted: []ID{Proxy, ProxyPublic}}})
			if err != nil {
				t.Fatal(err)
			}
			req := ExposureRequest{Slug: "site", Host: "site", Audience: AudienceCurrent,
				Handler: marked("site"), Permitted: []ID{c.wanted}}
			if c.wanted == ProxyPublic {
				req.Visibility = "public"
				req.PrivateHandler = marked("private")
			} else {
				req.Visibility = "private"
			}
			res, err := m.ServeExposure(context.Background(), req)
			if !errors.Is(err, ErrNotConfigured) {
				t.Fatalf("err = %v", err)
			}
			if ep, ok := endpointOf(res, c.wanted); !ok || ep.Configured || ep.State == stateReady {
				t.Fatalf("endpoint: %+v", res.Endpoints)
			}
			httpReq, _ := http.NewRequest(http.MethodGet, "http://"+pn.Addr()+"/", nil)
			httpReq.Host = "site.site.example.org"
			httpRes, err := http.DefaultClient.Do(httpReq)
			if err != nil {
				t.Fatal(err)
			}
			httpRes.Body.Close()
			if httpRes.StatusCode != http.StatusNotFound {
				t.Fatalf("attached listener served the other kind: %d", httpRes.StatusCode)
			}
		})
	}
}
