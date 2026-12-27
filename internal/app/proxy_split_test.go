package app

import (
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/provider"
	"github.com/gosuda/flats/internal/expose/proxy"
	"github.com/gosuda/flats/internal/ostest"
	"github.com/gosuda/flats/internal/store"
)

const testProxyPublicTemplate = "https://{host}.pub.example.org"

func splitVisibility(t *testing.T, svc *core.Service, slug string, vis store.Visibility) {
	t.Helper()
	r, err := svc.SetVisibility(t.Context(), slug, vis, core.ViaConsole, "")
	if err != nil || r.Approval == nil {
		t.Fatalf("visibility %s: %v %+v", vis, err, r)
	}
	if _, err := svc.Decide(t.Context(), r.Approval.ID, true); err != nil {
		t.Fatal(err)
	}
}

func splitAllow(t *testing.T, svc *core.Service, slug string, id core.ProviderID) {
	t.Helper()
	if err := svc.SetProviderPermission(t.Context(), slug, string(id), true, core.ViaConsole); err != nil {
		t.Fatalf("allow %s on %s: %v", id, slug, err)
	}
}

func splitEndpoint(t *testing.T, h *Host, slug string, id core.ProviderID) core.ExposureEndpoint {
	t.Helper()
	f, err := h.Svc.GetFlat(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range f.Endpoints {
		if ep.Provider == id {
			return ep
		}
	}
	t.Fatalf("no %s endpoint in %+v", id, f.Endpoints)
	return core.ExposureEndpoint{}
}

func proxyGet(t *testing.T, addr, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("X-Forwarded-Proto", "https")
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

func TestSplitProxyListenersServePerKind(t *testing.T) {
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate,
		"network.permitted", "proxy,proxy-public"))
	privNet := h.proxyBackendFor(provider.Proxy).(*proxy.Net)
	pubNet := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	privAddr, pubAddr := privNet.Addr(), pubNet.Addr()
	ctx := t.Context()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != http.StatusNotFound {
		t.Fatalf("Private site appeared on the public listener before approval: %d", code)
	}
	splitVisibility(t, h.Svc, "site", store.Public)

	f, err := h.Svc.GetFlat(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	if f.PrivateURL != "https://site.site.example.org" || f.PublicURL != "https://site.pub.example.org" {
		t.Fatalf("urls private %q public %q", f.PrivateURL, f.PublicURL)
	}
	privEp := splitEndpoint(t, h, "site", core.ProviderProxy)
	if !privEp.Ready || privEp.URL != "https://site.site.example.org" {
		t.Fatalf("proxy endpoint: %+v", privEp)
	}
	pubEp := splitEndpoint(t, h, "site", core.ProviderProxyPublic)
	if !pubEp.Ready || pubEp.URL != "https://site.pub.example.org" || pubEp.Detail != proxy.Detail {
		t.Fatalf("proxy-public endpoint: %+v", pubEp)
	}

	if code, body := proxyGet(t, privAddr, "site.site.example.org"); code != 200 || !strings.Contains(body, "site content") {
		t.Fatalf("private listener: %d %.200q", code, body)
	}
	if code, body := proxyGet(t, pubAddr, "site.pub.example.org"); code != 200 || !strings.Contains(body, "site content") {
		t.Fatalf("public listener: %d %.200q", code, body)
	}
	if code := proxyStatus(t, privAddr, "site.pub.example.org"); code != 404 {
		t.Fatalf("public name on the private listener: %d", code)
	}
	if code := proxyStatus(t, pubAddr, "site.site.example.org"); code != 404 {
		t.Fatalf("private name on the public listener: %d", code)
	}

	deploySite(t, h.Svc, "priv", "<p>priv content</p>")
	splitAllow(t, h.Svc, "priv", core.ProviderProxy)
	preview, err := h.Svc.OpenPreview(ctx, "priv", 0)
	if err != nil {
		t.Fatal(err)
	}
	if code := proxyStatus(t, privAddr, preview.Host+".site.example.org"); code != 200 {
		t.Fatalf("preview on the private listener: %d", code)
	}
	if code := proxyStatus(t, pubAddr, preview.Host+".pub.example.org"); code != 404 {
		t.Fatalf("preview on the public listener: %d", code)
	}

	if p := providerByID(t, h, client, "proxy"); !p.Enabled || !p.Configured || p.BindError != "" || p.Address != "http://"+privAddr || p.Template != testProxyTemplate {
		t.Fatalf("proxy info: %+v", p)
	}
	if p := providerByID(t, h, client, "proxy-public"); !p.Enabled || !p.Configured || p.BindError != "" || p.Address != "http://"+pubAddr || p.Template != testProxyPublicTemplate {
		t.Fatalf("proxy-public info: %+v", p)
	}

	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if !ostest.ListenerClosed(t, privNet.Listener()) || !ostest.ListenerClosed(t, pubNet.Listener()) {
		t.Fatal("shutdown left a split proxy listener open")
	}
}

func TestSplitProxyIndependentLifecycle(t *testing.T) {
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate))
	ctx := t.Context()
	if code, out := setHost(t, h, client, "proxy", true); code != 200 {
		t.Fatalf("turn on proxy: %d %v", code, out)
	}
	if code, out := setHost(t, h, client, "proxy-public", true); code != 200 {
		t.Fatalf("turn on proxy-public beside proxy: %d %v", code, out)
	}
	privNet := h.proxyBackendFor(provider.Proxy).(*proxy.Net)
	pubNet := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	privAddr, pubAddr := privNet.Addr(), pubNet.Addr()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	splitVisibility(t, h.Svc, "site", store.Public)
	if code := proxyStatus(t, privAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("private route: %d", code)
	}
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route: %d", code)
	}

	if err := h.Svc.SetProviderPermission(ctx, "site", "proxy", false, core.ViaConsole); err != nil {
		t.Fatal(err)
	}
	if code, out := setHost(t, h, client, "proxy", false); code != 200 {
		t.Fatalf("turn off proxy: %d %v", code, out)
	}
	if !ostest.ListenerClosed(t, privNet.Listener()) {
		t.Fatal("the private listener stayed open")
	}
	if h.proxyBackendFor(provider.Proxy) != nil {
		t.Fatal("the private backend stayed")
	}
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route after proxy off: %d", code)
	}
	if code, out := setHost(t, h, client, "proxy", true); code != 200 {
		t.Fatalf("turn proxy back on: %d %v", code, out)
	}
	privNet = h.proxyBackendFor(provider.Proxy).(*proxy.Net)
	privAddr = privNet.Addr()
	if proxyStatus(t, privAddr, "site.site.example.org") != 404 {
		t.Fatal("the private listener did not come back without the route")
	}
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route after proxy back on: %d", code)
	}

	if code, _ := setHost(t, h, client, "proxy-public", false); code != http.StatusConflict {
		t.Fatalf("proxy-public off while allowed: %d", code)
	}
	splitVisibility(t, h.Svc, "site", store.Private)
	if err := h.Svc.SetProviderPermission(ctx, "site", "proxy-public", false, core.ViaConsole); err != nil {
		t.Fatal(err)
	}
	if code, out := setHost(t, h, client, "proxy-public", false); code != 200 {
		t.Fatalf("turn off proxy-public: %d %v", code, out)
	}
	if !ostest.ListenerClosed(t, pubNet.Listener()) || h.proxyBackendFor(provider.ProxyPublic) != nil {
		t.Fatal("the public listener stayed open")
	}
	if ostest.ListenerClosed(t, privNet.Listener()) {
		t.Fatal("turning proxy-public off closed the private listener")
	}
}

func TestSplitProxyPerKindBindErrorAtStart(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	takenAddr := taken.Addr().String()
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", takenAddr, "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate,
		"network.permitted", "proxy,proxy-public"))
	pubAddr := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net).Addr()
	ctx := t.Context()
	if p := providerByID(t, h, client, "proxy"); !p.Enabled || !p.Configured || !strings.Contains(p.BindError, "cannot bind proxy.addr "+takenAddr) || p.Status == nil || !strings.Contains(p.Status.Detail, takenAddr) {
		t.Fatalf("proxy info: %+v", p)
	}
	if p := providerByID(t, h, client, "proxy-public"); !p.Enabled || !p.Configured || p.BindError != "" || p.Address != "http://"+pubAddr || !listening(pubAddr) {
		t.Fatalf("proxy-public info: %+v", p)
	}
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	splitVisibility(t, h.Svc, "site", store.Public)
	if code, body := proxyGet(t, pubAddr, "site.pub.example.org"); code != 200 || !strings.Contains(body, "site content") {
		t.Fatalf("public route before failed proxy grant: %d %.200q", code, body)
	}
	if err := h.Svc.SetProviderPermission(ctx, "site", "proxy", true, core.ViaConsole); !errors.Is(err, core.ErrProviderNotReady) {
		t.Fatalf("grant proxy over a failed listener: %v", err)
	}
	if code, body := proxyGet(t, pubAddr, "site.pub.example.org"); code != 200 || !strings.Contains(body, "site content") {
		t.Fatalf("public route: %d %.200q", code, body)
	}
	if ep := splitEndpoint(t, h, "site", core.ProviderProxy); ep.State != "error" || ep.Ready || !strings.Contains(ep.Detail, "cannot bind proxy.addr "+takenAddr) {
		t.Fatalf("failed proxy endpoint: %+v", ep)
	}
	if ep := splitEndpoint(t, h, "site", core.ProviderProxyPublic); !ep.Ready || ep.URL != "https://site.pub.example.org" {
		t.Fatalf("public endpoint: %+v", ep)
	}
}

func TestSplitProxyTurnOnTakenPublicAddrRefused(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	takenAddr := taken.Addr().String()
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", takenAddr, "proxy-public.url_template", testProxyPublicTemplate))
	if code, out := setHost(t, h, client, "proxy", true); code != 200 {
		t.Fatalf("turn on proxy: %d %v", code, out)
	}
	privAddr := h.proxyBackendFor(provider.Proxy).(*proxy.Net).Addr()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	if code, out := setHost(t, h, client, "proxy-public", true); code != http.StatusConflict || !strings.Contains(out["error"].(string), "proxy-public.addr "+takenAddr) {
		t.Fatalf("turn on proxy-public over a taken address: %d %v", code, out)
	}
	if got := configPermitted(t, h); len(got) != 1 || got[0] != "proxy" {
		t.Fatalf("network.permitted after the refusal: %v", got)
	}
	if h.proxyBackendFor(provider.ProxyPublic) != nil || h.Providers.HostAllows(provider.ProxyPublic) {
		t.Fatal("the refused turn-on changed proxy-public")
	}
	if p := providerByID(t, h, client, "proxy-public"); p.Enabled || p.Configured {
		t.Fatalf("proxy-public info after the refusal: %+v", p)
	}
	if code := proxyStatus(t, privAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("private route after the refusal: %d", code)
	}
}

func TestSplitProxyReloadKeepsActivePublicListenerAddress(t *testing.T) {
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"network.permitted", "proxy-public"))
	ctx := t.Context()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	splitVisibility(t, h.Svc, "site", store.Public)
	shared := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	sharedAddr := shared.Addr()
	if p := providerByID(t, h, client, "proxy-public"); p.Address != "http://"+sharedAddr || p.Template != testProxyTemplate {
		t.Fatalf("shared proxy-public info: %+v", p)
	}
	if code := proxyStatus(t, sharedAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("shared public route: %d", code)
	}
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Set("proxy-public.addr", "127.0.0.1:0"); err != nil {
			return err
		}
		return d.Set("proxy-public.url_template", testProxyPublicTemplate)
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	still := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	if still != shared || still.Addr() != sharedAddr || ostest.ListenerClosed(t, shared.Listener()) {
		t.Fatalf("the reload moved the active public listener to %s", still.Addr())
	}
	if p := providerByID(t, h, client, "proxy-public"); p.Address != "http://"+sharedAddr || p.Template != testProxyPublicTemplate {
		t.Fatalf("proxy-public info after the reload: %+v", p)
	}
	if code := proxyStatus(t, sharedAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route at its new template on the old listener: %d", code)
	}
	if code := proxyStatus(t, sharedAddr, "site.site.example.org"); code != 404 {
		t.Fatalf("old template on the old listener: %d", code)
	}
	if code, out := setHost(t, h, client, "proxy", true); code != 200 {
		t.Fatalf("turn on proxy in split mode: %d %v", code, out)
	}
	privNet := h.proxyBackendFor(provider.Proxy).(*proxy.Net)
	if privNet.Addr() == sharedAddr {
		t.Fatal("the private listener took the public listener's address")
	}
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	if code := proxyStatus(t, privNet.Addr(), "site.site.example.org"); code != 200 {
		t.Fatalf("private route: %d", code)
	}
	if code := proxyStatus(t, sharedAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route after proxy on: %d", code)
	}
}

func TestSplitProxyPrivateBindFailureStillRegistersPublic(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	takenAddr := taken.Addr().String()
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", takenAddr, "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate,
		"network.permitted", "proxy,proxy-public"))
	pubAddr := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net).Addr()
	ctx := t.Context()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	if err := h.Svc.SetProviderPermission(ctx, "site", "proxy", true, core.ViaConsole); !errors.Is(err, core.ErrProviderNotReady) {
		t.Fatalf("grant proxy over a failed listener: %v", err)
	}
	if ok, err := h.Store.ProviderPermitted(ctx, "site", "proxy"); err != nil || !ok {
		t.Fatalf("proxy grant recorded: %v %v", ok, err)
	}
	splitVisibility(t, h.Svc, "site", store.Public)
	if code, body := proxyGet(t, pubAddr, "site.pub.example.org"); code != 200 || !strings.Contains(body, "site content") {
		t.Fatalf("public route over failed private listener: %d %.200q", code, body)
	}
	if code := proxyStatus(t, pubAddr, "site.site.example.org"); code != 404 {
		t.Fatalf("private route exposed on the public listener: %d", code)
	}
	if ep := splitEndpoint(t, h, "site", core.ProviderProxy); ep.State != "error" || ep.Ready || !strings.Contains(ep.Detail, takenAddr) {
		t.Fatalf("failed proxy endpoint: %+v", ep)
	}
	if ep := splitEndpoint(t, h, "site", core.ProviderProxyPublic); !ep.Ready || ep.URL != "https://site.pub.example.org" {
		t.Fatalf("public endpoint: %+v", ep)
	}
	if err := h.Svc.SetProviderPermission(ctx, "site", "proxy", true, core.ViaConsole); !errors.Is(err, core.ErrProviderNotReady) {
		t.Fatalf("re-grant proxy over a failed listener: %v", err)
	}
	if code, body := proxyGet(t, pubAddr, "site.pub.example.org"); code != 200 || !strings.Contains(body, "site content") {
		t.Fatalf("public route after re-grant: %d %.200q", code, body)
	}
	if p := providerByID(t, h, client, "proxy"); !strings.Contains(p.BindError, "cannot bind proxy.addr "+takenAddr) {
		t.Fatalf("proxy bind error info: %+v", p)
	}
}

func TestRetainedProxyTemplateOrdersOverlappingReads(t *testing.T) {
	old, err := config.ParseTemplate("https://{host}.old.example.org")
	if err != nil {
		t.Fatal(err)
	}
	updated, err := config.ParseTemplate("https://{host}.new.example.org")
	if err != nil {
		t.Fatal(err)
	}
	sampled, release := make(chan struct{}), make(chan struct{})
	var phase atomic.Int32
	holder := newRetainedProxyTemplate(provider.ProxyPublic, func() (config.Template, bool, bool) {
		switch phase.Load() {
		case 0:
			close(sampled)
			<-release
			return old, false, true
		case 1:
			return updated, false, true
		default:
			return config.Template{}, false, false
		}
	})
	inFlight := make(chan config.Template, 1)
	go func() {
		inFlight <- holder.template()
	}()
	<-sampled
	phase.Store(1)
	refreshed := make(chan config.Template, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		value, _ := holder.retainedTemplate()
		refreshed <- value
	}()
	<-started
	var captured config.Template
	select {
	case captured = <-refreshed:
		close(release)
	case <-time.After(100 * time.Millisecond):
		close(release)
		captured = <-refreshed
	}
	if got := <-inFlight; got.URL("blog") != old.URL("blog") {
		t.Fatalf("in-flight template = %q, want old %q", got.URL("blog"), old.URL("blog"))
	}
	if captured.URL("blog") != updated.URL("blog") {
		t.Fatalf("refreshed retained template = %q, want new %q", captured.URL("blog"), updated.URL("blog"))
	}
	phase.Store(2)
	if got := holder.template().URL("blog"); got != "https://blog.new.example.org" {
		t.Fatalf("template after permission removal = %q, want %q", got, "https://blog.new.example.org")
	}
}

func TestSplitProxyReloadToSharedKeepsRetainedPublicTemplate(t *testing.T) {
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate,
		"network.permitted", "proxy,proxy-public"))
	ctx := t.Context()
	privNet := h.proxyBackendFor(provider.Proxy).(*proxy.Net)
	pubNet := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	privAddr, pubAddr := privNet.Addr(), pubNet.Addr()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	splitVisibility(t, h.Svc, "site", store.Public)
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route before reload: %d", code)
	}
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Unset("proxy-public.addr"); err != nil {
			return err
		}
		if err := d.Unset("proxy-public.url_template"); err != nil {
			return err
		}
		return d.Set("network.permitted", "proxy")
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	still := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	if still != pubNet || still.Addr() != pubAddr || ostest.ListenerClosed(t, pubNet.Listener()) {
		t.Fatalf("the reload replaced the retained public listener: %s", still.Addr())
	}
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("retained public route after reload to shared: %d", code)
	}
	if code := proxyStatus(t, pubAddr, "site.site.example.org"); code != 404 {
		t.Fatalf("retained public listener switched to the shared template: %d", code)
	}
	if p := providerByID(t, h, client, "proxy-public"); p.Template != testProxyPublicTemplate {
		t.Fatalf("proxy-public template after reload to shared: %+v", p)
	}
	if ep := splitEndpoint(t, h, "site", core.ProviderProxyPublic); ep.URL != "https://site.pub.example.org" {
		t.Fatalf("public endpoint url after reload to shared: %+v", ep)
	}
	if code := proxyStatus(t, privAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("private route after reload: %d", code)
	}
	splitVisibility(t, h.Svc, "site", store.Private)
	if err := h.Svc.SetProviderPermission(ctx, "site", "proxy-public", false, core.ViaConsole); err != nil {
		t.Fatalf("revoke proxy-public: %v", err)
	}
	if code, out := setHost(t, h, client, "proxy-public", false); code != 200 {
		t.Fatalf("turn proxy-public off: %d %v", code, out)
	}
	if !ostest.ListenerClosed(t, pubNet.Listener()) {
		t.Fatal("turning proxy-public off left the retained listener open")
	}
	if p := providerByID(t, h, client, "proxy-public"); p.Enabled || p.Configured || p.Template != testProxyTemplate {
		t.Fatalf("proxy-public info after genuine turn-off: %+v", p)
	}
	if code := proxyStatus(t, privAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("private route after proxy-public off: %d", code)
	}
}

func TestSplitProxyReloadToSharedPermittedPublicUsesSharedTemplate(t *testing.T) {
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate,
		"network.permitted", "proxy,proxy-public"))
	ctx := t.Context()
	privNet := h.proxyBackendFor(provider.Proxy).(*proxy.Net)
	pubNet := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	privAddr, pubAddr := privNet.Addr(), pubNet.Addr()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	splitVisibility(t, h.Svc, "site", store.Public)
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route before reload: %d", code)
	}
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Unset("proxy-public.addr"); err != nil {
			return err
		}
		if err := d.Unset("proxy-public.url_template"); err != nil {
			return err
		}
		return d.Set("network.permitted", "proxy-public")
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	still := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	if still != pubNet || still.Addr() != pubAddr || ostest.ListenerClosed(t, pubNet.Listener()) {
		t.Fatalf("the reload replaced the retained public listener: %s", still.Addr())
	}
	if code := proxyStatus(t, pubAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("public route at the shared template after reload to shared permitted: %d", code)
	}
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 404 {
		t.Fatalf("retained public listener kept its split template: %d", code)
	}
	if p := providerByID(t, h, client, "proxy-public"); p.Template != testProxyTemplate {
		t.Fatalf("proxy-public template after reload to shared permitted: %+v", p)
	}
	if ep := splitEndpoint(t, h, "site", core.ProviderProxyPublic); ep.URL != "https://site.site.example.org" {
		t.Fatalf("public endpoint url after reload to shared permitted: %+v", ep)
	}
	if code := proxyStatus(t, privAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("private route after reload: %d", code)
	}
	const shared2Template = "https://{host}.shared2.example.org"
	if _, err := h.Svc.UpdateSettings(ctx, map[string]string{core.SetProxyTemplate: shared2Template}); err != nil {
		t.Fatal(err)
	}
	if code := proxyStatus(t, pubAddr, "site.shared2.example.org"); code != 200 {
		t.Fatalf("public route at shared2 after UpdateSettings: %d", code)
	}
	if code := proxyStatus(t, pubAddr, "site.site.example.org"); code != 404 {
		t.Fatalf("public route at the old shared template after UpdateSettings: %d", code)
	}
	if p := providerByID(t, h, client, "proxy-public"); p.Template != shared2Template {
		t.Fatalf("proxy-public template after UpdateSettings: %+v", p)
	}
	if ep := splitEndpoint(t, h, "site", core.ProviderProxyPublic); ep.URL != "https://site.shared2.example.org" {
		t.Fatalf("public endpoint url after UpdateSettings: %+v", ep)
	}
}

func TestRetainedProxyTemplateBlocksConsoleOriginUntilRetired(t *testing.T) {
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate,
		"network.permitted", "proxy,proxy-public"))
	ctx := t.Context()
	pubNet := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	pubAddr := pubNet.Addr()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	splitVisibility(t, h.Svc, "site", store.Public)
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Unset("proxy-public.addr"); err != nil {
			return err
		}
		if err := d.Unset("proxy-public.url_template"); err != nil {
			return err
		}
		return d.Set("network.permitted", "proxy")
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	still := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	if still != pubNet || still.Addr() != pubAddr || ostest.ListenerClosed(t, pubNet.Listener()) {
		t.Fatalf("the reload replaced the retained public listener: %s", still.Addr())
	}
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("retained public route after reload to shared: %d", code)
	}
	if code := proxyStatus(t, pubAddr, "site.site.example.org"); code != 404 {
		t.Fatalf("retained public listener switched to the shared template: %d", code)
	}
	if _, err := h.Svc.UpdateSettings(ctx, map[string]string{core.SetExternalOrigins: "https://console.example.org"}); err != nil {
		t.Fatalf("set console origin: %v", err)
	}
	if got := h.Svc.ExternalConsoleOrigins(); len(got) != 1 || got[0] != "https://console.example.org" {
		t.Fatalf("external console origins: %v", got)
	}
	etagBefore := h.Svc.SettingsETag()
	originsBefore := h.Svc.ExternalConsoleOrigins()
	if _, err := h.Svc.UpdateSettings(ctx, map[string]string{core.SetExternalOrigins: "https://site.pub.example.org"}); err == nil || !strings.Contains(err.Error(), "retained") {
		t.Fatalf("overlapping retained origin: %v", err)
	}
	if got := h.Svc.ExternalConsoleOrigins(); len(got) != len(originsBefore) || (len(got) > 0 && got[0] != originsBefore[0]) {
		t.Fatalf("external console origins after refusal: %v", got)
	}
	if got := h.Svc.SettingsETag(); got != etagBefore {
		t.Fatalf("settings etag changed on refusal: %q -> %q", etagBefore, got)
	}
	splitVisibility(t, h.Svc, "site", store.Private)
	if err := h.Svc.SetProviderPermission(ctx, "site", "proxy-public", false, core.ViaConsole); err != nil {
		t.Fatalf("revoke proxy-public: %v", err)
	}
	if code, out := setHost(t, h, client, "proxy-public", false); code != 200 {
		t.Fatalf("turn proxy-public off: %d %v", code, out)
	}
	if !ostest.ListenerClosed(t, pubNet.Listener()) {
		t.Fatal("turning proxy-public off left the retained listener open")
	}
	if _, err := h.Svc.UpdateSettings(ctx, map[string]string{core.SetExternalOrigins: "https://site.pub.example.org"}); err != nil {
		t.Fatalf("set overlapping origin after retired: %v", err)
	}
	if got := h.Svc.ExternalConsoleOrigins(); len(got) != 1 || got[0] != "https://site.pub.example.org" {
		t.Fatalf("external console origins after retired: %v", got)
	}
}

func TestRetainedProxyTemplateBlocksReloadWithOverlappingOrigin(t *testing.T) {
	h, client := startConfigHost(t, proxyConfig(t,
		"proxy.addr", "127.0.0.1:0", "proxy.url_template", testProxyTemplate,
		"proxy-public.addr", "127.0.0.1:0", "proxy-public.url_template", testProxyPublicTemplate,
		"network.permitted", "proxy,proxy-public"))
	ctx := t.Context()
	privNet := h.proxyBackendFor(provider.Proxy).(*proxy.Net)
	pubNet := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	privAddr, pubAddr := privNet.Addr(), pubNet.Addr()
	deploySite(t, h.Svc, "site", "<p>site content</p>")
	splitAllow(t, h.Svc, "site", core.ProviderProxy)
	splitAllow(t, h.Svc, "site", core.ProviderProxyPublic)
	splitVisibility(t, h.Svc, "site", store.Public)
	etagBefore := h.Svc.SettingsETag()
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Unset("proxy-public.addr"); err != nil {
			return err
		}
		if err := d.Unset("proxy-public.url_template"); err != nil {
			return err
		}
		if err := d.Set("network.permitted", "proxy"); err != nil {
			return err
		}
		return d.Set("console.external_origins", "https://site.pub.example.org")
	})
	if err := h.ReloadConfig(ctx); err == nil || !strings.Contains(err.Error(), "retained") {
		t.Fatalf("reload with overlapping retained origin: %v", err)
	}
	if !h.Svc.SplitProxy() {
		t.Fatal("split proxy should still be enabled after the refused reload")
	}
	if got := strings.Join(h.Svc.PermittedNetworks(), ","); got != "proxy,proxy-public" {
		t.Fatalf("permitted networks after the refused reload: %q", got)
	}
	if got := h.Svc.SettingsETag(); got != etagBefore {
		t.Fatalf("settings etag changed on refused reload: %q -> %q", etagBefore, got)
	}
	if got := h.Svc.ExternalConsoleOrigins(); len(got) != 0 {
		t.Fatalf("external console origins after refused reload: %v", got)
	}
	still := h.proxyBackendFor(provider.ProxyPublic).(*proxy.Net)
	if still != pubNet || still.Addr() != pubAddr || ostest.ListenerClosed(t, pubNet.Listener()) {
		t.Fatalf("the refused reload replaced the public listener: %s", still.Addr())
	}
	if code := proxyStatus(t, pubAddr, "site.pub.example.org"); code != 200 {
		t.Fatalf("public route after refused reload: %d", code)
	}
	if code := proxyStatus(t, pubAddr, "site.site.example.org"); code != 404 {
		t.Fatalf("public listener template after refused reload: %d", code)
	}
	if code := proxyStatus(t, privAddr, "site.site.example.org"); code != 200 {
		t.Fatalf("private route after refused reload: %d", code)
	}
	if p := providerByID(t, h, client, "proxy-public"); p.Template != testProxyPublicTemplate {
		t.Fatalf("proxy-public template after refused reload: %+v", p)
	}
}
