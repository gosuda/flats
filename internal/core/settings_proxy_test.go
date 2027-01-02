package core_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/store"
)

func proxySettingsDoc(t *testing.T, kv ...string) *config.Document {
	t.Helper()
	doc, err := config.New(config.NewInstanceID(), config.ScratchDataDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(kv); i += 2 {
		if err := doc.Set(kv[i], kv[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	return doc
}

func TestProxySettingsSplitSelection(t *testing.T) {
	if key, ok := core.SettingConfigKey(core.SetProxyPublicTemplate); !ok || key != config.ProxyPublicTemplateKey {
		t.Fatalf("SettingConfigKey(SetProxyPublicTemplate) = %q, %v", key, ok)
	}
	if got := core.Defaults[core.SetProxyPublicTemplate]; got != "" {
		t.Fatalf("default SetProxyPublicTemplate = %q, want empty", got)
	}
	doc := proxySettingsDoc(t,
		config.ProxyTemplateKey, "https://{host}.site.example.org",
		"proxy-public.addr", "127.0.0.1:7881",
		config.ProxyPublicTemplateKey, "https://{host}.pub.example.org",
		"network.permitted", "proxy,proxy-public",
	)
	src, err := core.NewSettingsSource(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !src.SplitProxy() {
		t.Fatal("SplitProxy() = false with proxy-public.addr set")
	}
	pub := src.Proxy(core.ProviderProxyPublic)
	if pub.Addr != "127.0.0.1:7881" || pub.Template.String() != "https://{host}.pub.example.org" {
		t.Errorf("Proxy(proxy-public) = %+v", pub)
	}
	priv := src.Proxy(core.ProviderProxy)
	if priv.Addr != "127.0.0.1:7880" || priv.Template.String() != "https://{host}.site.example.org" {
		t.Errorf("Proxy(proxy) = %+v", priv)
	}
}

func TestProxySettingsSharedFallback(t *testing.T) {
	doc := proxySettingsDoc(t,
		config.ProxyTemplateKey, "https://{host}.site.example.org",
		"network.permitted", "proxy-public",
	)
	src, err := core.NewSettingsSource(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if src.SplitProxy() {
		t.Fatal("SplitProxy() = true without proxy-public.addr")
	}
	pub := src.Proxy(core.ProviderProxyPublic)
	priv := src.Proxy(core.ProviderProxy)
	if pub != priv {
		t.Errorf("shared Proxy(proxy-public) = %+v, want Proxy(proxy) %+v", pub, priv)
	}
	if pub.Addr != "127.0.0.1:7880" || pub.Template.String() != "https://{host}.site.example.org" {
		t.Errorf("shared effective proxy = %+v", pub)
	}
}

func TestProxySettingsLiveTemplateAndConfigView(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	doc := proxySettingsDoc(t,
		config.ProxyTemplateKey, "https://{host}.site.example.org",
		"proxy-public.addr", "127.0.0.1:7881",
		config.ProxyPublicTemplateKey, "https://{host}.pub.example.org",
		"network.permitted", "proxy,proxy-public",
	)
	src, err := core.NewSettingsSource(doc, &core.SettingsFile{Mode: "config", Hash: "h0", Save: func(expected string, apply func(*config.Document) error) (string, error) {
		return "h1", apply(doc.Clone())
	}})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "flats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc, err := core.New(ctx, core.Config{DataDir: dir, Store: st, Settings: src, Logf: t.Logf, Now: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if !svc.SplitProxy() {
		t.Fatal("Service.SplitProxy() = false with proxy-public.addr set")
	}
	if got := svc.ProxyConfig(core.ProviderProxyPublic); got != src.Proxy(core.ProviderProxyPublic) {
		t.Fatalf("Service.ProxyConfig(proxy-public) = %+v, SettingsSource = %+v", got, src.Proxy(core.ProviderProxyPublic))
	}
	view, err := svc.SettingsConfig()
	if err != nil {
		t.Fatal(err)
	}
	if view == nil {
		t.Fatalf("ConfigView = nil")
	}
	if view.Proxy.Addr != "127.0.0.1:7880" || view.ProxyPublic.Addr != "127.0.0.1:7881" {
		t.Fatalf("ConfigView proxy addresses = %+v / %+v", view.Proxy, view.ProxyPublic)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"proxy_public":{"addr":"127.0.0.1:7881"}`) {
		t.Errorf("ConfigView JSON = %s", raw)
	}

	if _, err := svc.UpdateSettings(ctx, map[string]string{core.SetProxyPublicTemplate: "https://{host}.pub2.example.org"}); err != nil {
		t.Fatal(err)
	}
	pub := svc.ProxyConfig(core.ProviderProxyPublic)
	if pub.Addr != "127.0.0.1:7881" || pub.Template.String() != "https://{host}.pub2.example.org" {
		t.Errorf("after live public template save, ProxyConfig(proxy-public) = %+v", pub)
	}
	if priv := svc.ProxyConfig(core.ProviderProxy); priv.Template.String() != "https://{host}.site.example.org" {
		t.Errorf("after live public template save, ProxyConfig(proxy) = %+v", priv)
	}
	if _, err := svc.UpdateSettings(ctx, map[string]string{core.SetProxyPublicTemplate: "https://{host}.other.example.org:443"}); err == nil {
		t.Fatal("UpdateSettings accepted a public template with the default port")
	}
	if got := svc.ProxyConfig(core.ProviderProxyPublic); got != pub {
		t.Errorf("refused live template change altered ProxyConfig(proxy-public): %+v, want %+v", got, pub)
	}
}
