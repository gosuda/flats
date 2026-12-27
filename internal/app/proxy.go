package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"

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
	cfg, _, _ := h.proxySnapshotFor(id)
	return cfg
}

// proxySnapshotFor is the effective proxy config snapshot for id, or the
// zero config when neither the service nor the settings are available.
func (h *Host) proxySnapshotFor(id provider.ID) (config.ProxyConfig, bool, bool) {
	if h.Svc != nil {
		return h.Svc.ProxyEffective(core.ProviderID(id))
	}
	if h.settings != nil {
		return h.settings.ProxyEffective(core.ProviderID(id))
	}
	return config.ProxyConfig{}, false, false
}

// retainedProxyTemplate resolves a reverse proxy listener's template,
// retaining the last template seen while the proxies are split for
// ProxyPublic so switching to the shared listener keeps serving it.
type retainedProxyTemplate struct {
	snapshot func() (config.Template, bool, bool)
	retain   bool
	mu       sync.Mutex
	last     config.Template
	seen     bool
}

// newRetainedProxyTemplate returns a retainedProxyTemplate resolving id's
// template from snapshot. Only ProxyPublic retains a template; every other
// provider always serves the current template.
func newRetainedProxyTemplate(id provider.ID, snapshot func() (config.Template, bool, bool)) *retainedProxyTemplate {
	return &retainedProxyTemplate{snapshot: snapshot, retain: id == provider.ProxyPublic}
}

// template returns the current template from snapshot. When retain is set
// and the proxies are split or the template is permitted, it records that
// template as the last one seen; otherwise it returns the last recorded
// template when there is one, and the current template when there is not.
// When retain is not set it always returns the current template.
func (r *retainedProxyTemplate) template() config.Template {
	cur, split, permitted := r.snapshot()
	if !r.retain {
		return cur
	}
	if split || permitted {
		r.mu.Lock()
		r.last = cur
		r.seen = true
		r.mu.Unlock()
		return cur
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen {
		return r.last
	}
	return cur
}

// retainedTemplate returns the last retained template and whether one has
// been seen.
func (r *retainedProxyTemplate) retainedTemplate() (config.Template, bool) {
	if !r.retain {
		return config.Template{}, false
	}
	r.template()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last, r.seen
}

// retainedProxyTemplates returns the retained ProxyPublic template for
// candidate when switching to the shared listener would otherwise lose it,
// or nil when there is no such template. It does not take h.pmu.
func (h *Host) retainedProxyTemplates(candidate *config.Config) []config.Template {
	if candidate == nil || candidate.ProxyPublic.Addr != "" || slices.Contains(candidate.Network.Permitted, "proxy-public") {
		return nil
	}
	holder := h.proxyTemplateHolder(provider.ProxyPublic)
	if holder == nil {
		return nil
	}
	if tmpl, ok := holder.retainedTemplate(); ok && tmpl != (config.Template{}) {
		return []config.Template{tmpl}
	}
	return nil
}

// proxyTemplateHolder returns id's retained proxy template resolver, or nil
// when id has none.
func (h *Host) proxyTemplateHolder(id provider.ID) *retainedProxyTemplate {
	h.proxyTemplatesMu.Lock()
	defer h.proxyTemplatesMu.Unlock()
	return h.proxyTemplates[id]
}

// setProxyTemplateHolder records holder as id's retained proxy template
// resolver.
func (h *Host) setProxyTemplateHolder(id provider.ID, holder *retainedProxyTemplate) {
	h.proxyTemplatesMu.Lock()
	defer h.proxyTemplatesMu.Unlock()
	if h.proxyTemplates == nil {
		h.proxyTemplates = make(map[provider.ID]*retainedProxyTemplate)
	}
	h.proxyTemplates[id] = holder
}

// clearProxyTemplateHolder forgets id's retained proxy template resolver.
func (h *Host) clearProxyTemplateHolder(id provider.ID) {
	h.proxyTemplatesMu.Lock()
	defer h.proxyTemplatesMu.Unlock()
	delete(h.proxyTemplates, id)
}

// refreshRetainedProxyTemplates snapshots every retained proxy template
// resolver and calls template on each, so a template seen while the proxies
// are split is recorded before the mode changes.
func (h *Host) refreshRetainedProxyTemplates() {
	h.proxyTemplatesMu.Lock()
	holders := make([]*retainedProxyTemplate, 0, len(h.proxyTemplates))
	for _, holder := range h.proxyTemplates {
		holders = append(holders, holder)
	}
	h.proxyTemplatesMu.Unlock()
	for _, holder := range holders {
		if holder != nil {
			holder.template()
		}
	}
}

// proxyTemplateFor is the effective proxy template for id.
func (h *Host) proxyTemplateFor(id provider.ID) config.Template {
	if holder := h.proxyTemplateHolder(id); holder != nil {
		return holder.template()
	}
	return h.proxyConfigFor(id).Template
}

// splitProxy reports whether the two reverse proxy providers each have
// their own listener, rather than sharing one.
func (h *Host) splitProxy() bool {
	if h.Svc != nil {
		return h.Svc.SplitProxy()
	}
	if h.settings != nil {
		return h.settings.SplitProxy()
	}
	return false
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
	holder := newRetainedProxyTemplate(id, func() (config.Template, bool, bool) {
		cfg, split, permitted := h.proxySnapshotFor(id)
		return cfg.Template, split, permitted
	})
	n, err := listenProxy(proxyAddrKey(id, h.splitProxy()), cfg.Addr, holder.template)
	if err != nil {
		return nil, err
	}
	h.setProxyNetLocked(id, n)
	h.setProxyTemplateHolder(id, holder)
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
	h.clearProxyTemplateHolder(id)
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
