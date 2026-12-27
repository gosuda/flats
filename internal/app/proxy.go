package app

import (
	"context"
	"fmt"
	"net"
	"net/http"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/provider"
	"github.com/gosuda/flats/internal/expose/proxy"
)

// proxyKind reports whether id is one of the two reverse proxy providers,
// each with its own listener in split mode and one shared listener in
// shared mode.
func proxyKind(id provider.ID) bool { return id == provider.Proxy || id == provider.ProxyPublic }

// otherProxyKind is the other reverse proxy provider.
func otherProxyKind(id provider.ID) provider.ID {
	if id == provider.Proxy {
		return provider.ProxyPublic
	}
	return provider.Proxy
}

// listenProxy binds the reverse proxy listener at addr. The listener reads
// the template through template on every request, so a template saved in
// the settings applies at once.
func listenProxy(addrKey, addr string, template func() config.Template) (*proxy.Net, error) {
	n, err := proxy.Listen(addr, template)
	if err != nil {
		return nil, fmt.Errorf("the reverse proxy listener cannot bind %s %s: %w", addrKey, addr, err)
	}
	return n, nil
}

// proxyAddrKey is the config key naming id's proxy address: "proxy-public.addr"
// only for ProxyPublic in split mode, otherwise "proxy.addr".
func proxyAddrKey(id provider.ID, split bool) string {
	if split && id == provider.ProxyPublic {
		return "proxy-public.addr"
	}
	return "proxy.addr"
}

// failedProxy stands in for a reverse proxy listener that could not bind at
// start, so the host still starts and every proxy route reports the bind
// error. A restart retries the bind.
type failedProxy struct{ err error }

func (f failedProxy) Serve(context.Context, string, http.Handler) (string, error) { return "", f.err }
func (f failedProxy) Stop(string) error                                           { return nil }
func (f failedProxy) URL(string) string                                           { return "" }
func (f failedProxy) Close() error                                                { return nil }
func (f failedProxy) Status() core.NetStatus {
	return core.NetStatus{Kind: proxy.Kind, Detail: f.err.Error(), Hosts: []core.HostInfo{}}
}

// proxyAddressLocked is the address id's reverse proxy forwards to: the bound
// one while its listener runs, otherwise its saved proxy address. h.pmu is held.
func (h *Host) proxyAddressLocked(id provider.ID) string {
	if n, ok := h.proxyNets[id].(*proxy.Net); ok {
		return n.Addr()
	}
	if !h.splitProxy() {
		if n, ok := h.proxyNets[otherProxyKind(id)].(*proxy.Net); ok {
			return n.Addr()
		}
	}
	return h.proxyConfigFor(id).Addr
}

// proxyBindErrorLocked is the start-time bind error of id's reverse proxy
// listener, or "". h.pmu is held.
func (h *Host) proxyBindErrorLocked(id provider.ID) string {
	if f, ok := h.proxyNets[id].(failedProxy); ok {
		return f.err.Error()
	}
	return ""
}

// proxyConfigFor is the effective proxy config for id, or the zero config
// when no service is configured.
func (h *Host) proxyConfigFor(id provider.ID) config.ProxyConfig {
	if h.Svc == nil {
		return config.ProxyConfig{}
	}
	return h.Svc.ProxyConfig(core.ProviderID(id))
}

// proxyTemplateFor is the effective proxy template for id.
func (h *Host) proxyTemplateFor(id provider.ID) config.Template {
	return h.proxyConfigFor(id).Template
}

// splitProxy reports whether the two reverse proxy providers each have
// their own listener, rather than sharing one.
func (h *Host) splitProxy() bool {
	return h.Svc != nil && h.Svc.SplitProxy()
}

// setProxyNetLocked records n as id's reverse proxy listener. h.pmu is held.
func (h *Host) setProxyNetLocked(id provider.ID, n provider.ProxyNet) {
	if h.proxyNets == nil {
		h.proxyNets = make(map[provider.ID]provider.ProxyNet)
	}
	h.proxyNets[id] = n
}

// bindProxyLocked binds id's reverse proxy listener from its effective
// config, stores it, and attaches it to the providers. h.pmu is held.
func (h *Host) bindProxyLocked(id provider.ID) (*proxy.Net, error) {
	cfg := h.proxyConfigFor(id)
	n, err := listenProxy(proxyAddrKey(id, h.splitProxy()), cfg.Addr, func() config.Template {
		return h.proxyTemplateFor(id)
	})
	if err != nil {
		return nil, err
	}
	h.setProxyNetLocked(id, n)
	if h.testProxyBound != nil {
		h.testProxyBound(n)
	}
	h.Providers.AttachProxy(id, n)
	return n, nil
}

// closeProxyLocked detaches and closes id's reverse proxy listener and
// forgets it. h.pmu is held.
func (h *Host) closeProxyLocked(id provider.ID) {
	if n := h.proxyNets[id]; n != nil {
		h.Providers.DetachProxy(id)
		if err := n.Close(); err != nil {
			h.logf("reverse proxy listener shutdown: %v", err)
		}
	}
	delete(h.proxyNets, id)
}

// loopbackAddr reports whether host:port addr names a loopback address.
func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
