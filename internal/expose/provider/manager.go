package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/cfquick"
	"github.com/gosuda/flats/internal/expose/local"
	"github.com/gosuda/flats/internal/expose/portal"
	"github.com/gosuda/flats/internal/expose/tsnet"
	"github.com/gosuda/flats/internal/expose/zrok"
)

const (
	stateReady       = "ready"
	stateStarting    = "starting"
	stateError       = "error"
	stateStopped     = "stopped"
	stateUnavailable = "unavailable"
)

// ErrProviderNotPermitted means a non-local provider was requested without
// a host grant, without a per-flat permit, or on a draft/private route that
// cannot use a public provider. Callers should use errors.Is.
var ErrProviderNotPermitted = core.ErrProviderNotPermitted

// ErrNotConfigured means the host granted a provider but this process has
// no backend for it. The manager does not substitute another provider.
var ErrNotConfigured = fmt.Errorf("%w: provider is not configured", core.ErrProviderUnavailable)

// ExposureRequest uses the exact core-defined DTO and permission identifiers.
type ExposureRequest = core.ExposureRequest

// ExposureEndpoint is one route this call opened or refused.
type ExposureEndpoint = core.ExposureEndpoint

// ExposureResult is every route considered for one request.
type ExposureResult = core.ExposureResult

// PublicStopResult reports Funnel, Portal and zrok after a public route is removed.
// Unconfirmed entries may still be reachable. Private routes are not listed
// because they are left up.
type PublicStopResult = core.PublicStopResult

// Tailnet is the private tailnet plus Funnel on the same nodes.
// A non-nil value is not permission to publish.
type Tailnet interface {
	Serve(ctx context.Context, host string, h http.Handler, ephemeral bool) (string, error)
	Stop(host string) error
	URL(host string) string
	Status() core.NetStatus
	Close() error
	ServeFunnel(ctx context.Context, host string, h http.Handler) (string, error)
	StopFunnel(host string) error
	FunnelState(host string) ExposureEndpoint
}

// PortalNet is the public Portal backend. A non-nil value is not permission.
type PortalNet interface {
	Serve(ctx context.Context, slug string, h http.Handler, hidden bool) (string, error)
	// SetHidden changes the relay listing of a served slug.
	SetHidden(slug string, hidden bool) error
	Stop(slug string) error
	URL(slug string) string
	Status() core.NetStatus
	Close() error
}

// ZrokNet is the public zrok backend. A non-nil value is not permission.
type ZrokNet interface {
	Serve(ctx context.Context, slug string, h http.Handler) (string, error)
	// Stop deletes slug's share and keeps its name reserved.
	Stop(slug string) error
	// Retire deletes slug's share and releases its name.
	Retire(slug string) error
	// Reserved reports whether this host reserved slug's name and has not
	// released it, independently of current permissions or routes. An error
	// means the record could not be inspected.
	Reserved(slug string) (bool, error)
	URL(slug string) string
	Status() core.NetStatus
	Close() error
}

// QuickNet is the public Cloudflare quick tunnel backend. A non-nil value is
// not permission.
type QuickNet interface {
	Serve(ctx context.Context, slug string, h http.Handler) (string, error)
	// Stop closes slug's tunnel and keeps its record, so the next Serve
	// replays the same tunnel while Cloudflare has it.
	Stop(slug string) error
	// Retire closes slug's tunnel and deletes its record.
	Retire(slug string) error
	URL(slug string) string
	Status() core.NetStatus
	Close() error
}

// NetbirdNet is the NetBird backend: every flat runs on its own peer, named
// after its slug, which serves the flat's Private route inside the mesh
// (netbird) and its Public route through NetBird's reverse proxy
// (netbird-expose). Console domains run on peers of their own. A non-nil
// value is not permission.
type NetbirdNet interface {
	ServePrivate(ctx context.Context, host string, h http.Handler) (string, error)
	// StopPrivate stops serving host; its peer keeps its identity.
	StopPrivate(host string) error
	// RetirePrivate stops host and, once its peer serves nothing else,
	// deletes the peer's identity.
	RetirePrivate(host string) error
	PrivateURL(host string) string
	PrivateStatus() core.NetStatus

	ServePublic(ctx context.Context, slug string, h http.Handler) (string, error)
	// StopPublic ends slug's expose session; its peer keeps its identity.
	StopPublic(slug string) error
	// RetirePublic ends slug's expose session and retires its peer as
	// RetirePrivate does.
	RetirePublic(slug string) error
	PublicURL(slug string) string
	PublicStatus() core.NetStatus

	// ServeConsole serves a console domain on a peer of that name.
	ServeConsole(ctx context.Context, name string, h http.Handler) (string, error)
	StopConsole(name string) error
	// RetireConsole stops a console domain and deletes its peer identity.
	RetireConsole(name string) error
	ConsoleURL(name string) string
	ConsoleStatus() core.NetStatus
	// Hostnames returns the names console domain name's peer answers to
	// (its extra label and primary FQDN in NetBird DNS, and its overlay IP),
	// or nil while it does not run.
	Hostnames(name string) []string
	// IdentityForIP returns the FQDN of the NetBird peer at ip as console
	// domain name's peer sees it, or "".
	IdentityForIP(name, ip string) string

	// PeerCount reports how many peers run.
	PeerCount() int
	Close() error
}

// ProxyNet is the listener an operator's reverse proxy forwards to. A
// backend serves only the provider it is attached for, never the other
// proxy kind. A non-nil value is not permission.
type ProxyNet interface {
	Serve(ctx context.Context, host string, h http.Handler) (string, error)
	Stop(host string) error
	URL(host string) string
	Status() core.NetStatus
	Close() error
}

// TSNet adapts the concrete tailnet so callers outside this module can pass
// *tsnet.Net without a second implementation.
type TSNet struct{ *tsnet.Net }

// FunnelState implements Tailnet.
func (t TSNet) FunnelState(host string) ExposureEndpoint {
	if t.Net == nil {
		return ExposureEndpoint{Provider: Funnel, State: stateUnavailable, Detail: "tailscale is not configured"}
	}
	r := t.FunnelStatus(host)
	return ExposureEndpoint{Provider: Funnel, URL: r.URL, State: r.State, Detail: r.Detail}
}

// Options selects backends. Nil Tailscale, Portal or Zrok leaves that provider
// unconfigured even when the host file grants it.
type Options struct {
	Local     *local.Net
	Tailscale Tailnet
	Portal    PortalNet
	Zrok      ZrokNet
	CFQuick   QuickNet
	Netbird   NetbirdNet
	Proxies   map[ID]ProxyNet
	// ProxyTemplate returns the url_template in effect for id. The
	// approval policy names it while that proxy provider is granted,
	// because it decides the addresses an approval shows.
	ProxyTemplate func(ID) string
	// NetbirdStateDir holds the NetBird port records (default <dir>/netbird).
	// Manager reads it through the linked driver when no backend is attached,
	// so deleting a flat while NetBird is off still releases its ports.
	NetbirdStateDir string
	// TailscaleStateDir is the local tsnet state root. Manager uses it only
	// when no tailnet backend is configured, so deleting a legacy Local-only
	// flat can discard its old identity without contacting control.
	TailscaleStateDir string
	// ZrokStateDir holds the zrok name records (default <dir>/zrok). Manager
	// reads it when no zrok backend is configured, so deleting a flat whose
	// name is still reserved is refused instead of leaving the name behind.
	ZrokStateDir string
	// CFQuickStateDir holds the quick tunnel records (default
	// <dir>/cloudflare-quick). Manager deletes a deleted flat's record there
	// when no quick tunnel backend is configured.
	CFQuickStateDir string
	// PortalStateDir holds the Portal identity files (default <dir>/portal).
	// Manager gives an identity there a new token secret when no Portal
	// backend runs (docs/spec/portal-sign-in.md, rules 41 and 42).
	PortalStateDir string
	// Configuration is a canonical, non-secret desired backend configuration.
	// It must exclude credentials and transient connection readiness.
	Configuration string
	// Permission reads current per-flat opt-ins for status, without opening routes.
	// Nil is supported by standalone adapters; core still overlays current policy.
	Permission func(context.Context, string, ID) (bool, error)
	// Grants, when set, are the host grants (Permitted and PrivateBackend)
	// from config.json. The manager then neither reads nor writes the host
	// file, and Reload keeps these grants until the process restarts.
	Grants *File
}

// Manager opens routes. It does not implement PrivateNet or PublicNet.
type Manager struct {
	dir   string
	file  File
	fixed bool // grants came from Options.Grants
	local *local.Net
	// ts, portal and zrok may be attached after New (nil to set, never
	// removed); read them through tailnet, portalNet and zrokNet.
	bmu     sync.RWMutex
	ts      Tailnet
	portal  PortalNet
	zrok    ZrokNet
	cfquick QuickNet
	netbird NetbirdNet
	proxies map[ID]ProxyNet
	zmu     sync.RWMutex // read-held across a zrok open; DetachZrok holds it to write
	xmu     sync.RWMutex // read-held across a proxy open; DetachProxy holds it to write
	// gates serialize each slug's opens against its retirement:
	// ServeExposure holds its slug's gate shared from serve through route
	// registration, StopSlug holds it alone for its whole run, so an open
	// either registers before StopSlug's route snapshot (and is stopped by
	// it) or starts after StopSlug returned. Other slugs are not held up.
	gateMu        sync.Mutex
	gates         map[string]*slugGate
	proxyTemplate func(ID) string
	tailscaleDir  string
	zrokDir       string
	cfquickDir    string
	netbirdDir    string
	portalDir     string
	retirementDir string
	configuration string
	permission    func(context.Context, string, ID) (bool, error)

	gmu    sync.Mutex // serializes SetGrant's read-modify-write of the host file
	mu     sync.Mutex
	routes map[string]*route
	states map[string][]observedEndpoint
	// pendingTailnet records node retirement failures after Funnel itself is
	// confirmed closed. These are cleanup obligations, not public routes.
	pendingTailnet map[string]map[string]struct{} // slug -> hosts
}

type observedEndpoint struct {
	endpoint   ExposureEndpoint
	registered bool
}

type route struct {
	slug     string
	host     string
	audience Audience
	provider ID
}

// New loads dir's host file and keeps the supplied backends. It does not
// serve a flat and it does not contact a relay or a tailnet beyond whatever
// the backends already did.
func New(dir string, opts Options) (*Manager, error) {
	var f File
	if opts.Grants != nil {
		f = File{Version: 1, Permitted: slices.Clone(opts.Grants.Permitted), PrivateBackend: opts.Grants.PrivateBackend}
		if f.Permitted == nil {
			f.Permitted = []ID{}
		}
		f.Migration.GrantsFromState = []ID{}
		if err := validate(f); err != nil {
			return nil, err
		}
	} else {
		var err error
		if f, err = Load(dir); err != nil {
			return nil, err
		}
	}
	if opts.Local == nil {
		return nil, errors.New("provider: local network is required")
	}
	tailscaleDir := opts.TailscaleStateDir
	if tailscaleDir == "" {
		tailscaleDir = filepath.Join(dir, "tsnet")
	}
	netbirdDir := opts.NetbirdStateDir
	if netbirdDir == "" {
		netbirdDir = filepath.Join(dir, "netbird")
	}
	zrokDir := opts.ZrokStateDir
	if zrokDir == "" {
		zrokDir = filepath.Join(dir, "zrok")
	}
	cfquickDir := opts.CFQuickStateDir
	if cfquickDir == "" {
		cfquickDir = filepath.Join(dir, "cloudflare-quick")
	}
	portalDir := opts.PortalStateDir
	if portalDir == "" {
		portalDir = filepath.Join(dir, "portal")
	}
	return &Manager{
		dir:            dir,
		portalDir:      portalDir,
		zrokDir:        zrokDir,
		cfquickDir:     cfquickDir,
		cfquick:        opts.CFQuick,
		netbirdDir:     netbirdDir,
		file:           f,
		fixed:          opts.Grants != nil,
		local:          opts.Local,
		ts:             opts.Tailscale,
		portal:         opts.Portal,
		zrok:           opts.Zrok,
		netbird:        opts.Netbird,
		proxies:        proxyBackends(opts.Proxies),
		proxyTemplate:  opts.ProxyTemplate,
		tailscaleDir:   tailscaleDir,
		retirementDir:  filepath.Join(dir, "network-retirements"),
		configuration:  opts.Configuration,
		permission:     opts.Permission,
		routes:         map[string]*route{},
		states:         map[string][]observedEndpoint{},
		pendingTailnet: map[string]map[string]struct{}{},
	}, nil
}

func (m *Manager) tailnet() Tailnet       { return loadBackend(&m.bmu, &m.ts) }
func (m *Manager) portalNet() PortalNet   { return loadBackend(&m.bmu, &m.portal) }
func (m *Manager) zrokNet() ZrokNet       { return loadBackend(&m.bmu, &m.zrok) }
func (m *Manager) quickNet() QuickNet     { return loadBackend(&m.bmu, &m.cfquick) }
func (m *Manager) netbirdNet() NetbirdNet { return loadBackend(&m.bmu, &m.netbird) }
func (m *Manager) proxyNet(id ID) ProxyNet {
	m.bmu.RLock()
	defer m.bmu.RUnlock()
	return m.proxies[id]
}

func proxyBackends(in map[ID]ProxyNet) map[ID]ProxyNet {
	out := map[ID]ProxyNet{}
	for _, id := range []ID{Proxy, ProxyPublic} {
		if p := in[id]; p != nil {
			out[id] = p
		}
	}
	return out
}

// AttachProxy configures the reverse proxy backend, for a proxy provider the
// operator turns on while the host runs. It does not grant the provider and
// keeps a backend already attached.
func (m *Manager) AttachProxy(id ID, p ProxyNet) {
	if p == nil || (id != Proxy && id != ProxyPublic) {
		return
	}
	m.bmu.Lock()
	defer m.bmu.Unlock()
	if m.proxies == nil {
		m.proxies = map[ID]ProxyNet{}
	}
	if m.proxies[id] == nil {
		m.proxies[id] = p
	}
}

// DetachProxy removes the reverse proxy backend, for a proxy provider turned
// off while the host runs. It refuses while any route for id is registered.
func (m *Manager) DetachProxy(id ID) bool {
	if id != Proxy && id != ProxyPublic {
		return false
	}
	m.xmu.Lock() // waits for proxy opens in flight
	defer m.xmu.Unlock()
	m.mu.Lock()
	for _, r := range m.routes {
		if r.provider == id {
			m.mu.Unlock()
			return false
		}
	}
	m.mu.Unlock()
	m.bmu.Lock()
	delete(m.proxies, id)
	m.bmu.Unlock()
	return true
}

// AttachNetbird configures the NetBird backend once. It does not grant it.
func (m *Manager) AttachNetbird(n NetbirdNet) { attachBackend(&m.bmu, &m.netbird, n) }

// AttachTailnet configures the Tailscale backend once, for a provider the
// operator enables while the host runs. It does not grant the provider.
func (m *Manager) AttachTailnet(t Tailnet) { attachBackend(&m.bmu, &m.ts, t) }

// AttachPortal configures the Portal backend once. It does not grant Portal.
func (m *Manager) AttachPortal(p PortalNet) { attachBackend(&m.bmu, &m.portal, p) }

func (m *Manager) config() string {
	m.bmu.RLock()
	defer m.bmu.RUnlock()
	return m.configuration
}

// SetConfiguration replaces the backend configuration part of the policy
// token, for a backend attached while the host runs, so the token matches the
// one the next start computes.
func (m *Manager) SetConfiguration(c string) {
	m.bmu.Lock()
	m.configuration = c
	m.bmu.Unlock()
}

// AttachZrok configures the zrok backend once. It does not grant zrok.
func (m *Manager) AttachZrok(z ZrokNet) { attachBackend(&m.bmu, &m.zrok, z) }

// AttachCFQuick configures the Cloudflare quick tunnel backend once. It does
// not grant the provider.
func (m *Manager) AttachCFQuick(q QuickNet) { attachBackend(&m.bmu, &m.cfquick, q) }

// DetachZrok removes the zrok backend, for an account disconnected while the
// host runs. It refuses while any zrok route is registered.
func (m *Manager) DetachZrok() bool {
	m.zmu.Lock() // waits for zrok opens in flight
	defer m.zmu.Unlock()
	m.mu.Lock()
	for _, r := range m.routes {
		if r.provider == Zrok {
			m.mu.Unlock()
			return false
		}
	}
	m.mu.Unlock()
	m.bmu.Lock()
	m.zrok = nil
	m.bmu.Unlock()
	return true
}

// SetGrant records or removes a host grant. With Options.Grants (from
// config.json) it changes only this process's grants; the caller saves
// config.json. Otherwise it rewrites the host file. Local is always
// permitted. Removing a grant does not tear routes down; callers refuse a
// removal while flats still permit the provider.
func (m *Manager) SetGrant(id ID, permitted bool) (File, error) {
	if _, err := ParseID(string(id)); err != nil {
		return File{}, err
	}
	if id == Local {
		if !permitted {
			return File{}, errors.New("provider: local is always permitted")
		}
		return m.File(), nil
	}
	m.gmu.Lock()
	defer m.gmu.Unlock()
	f := m.File()
	if !m.fixed {
		var err error
		if f, err = Load(m.dir); err != nil {
			return File{}, err
		}
	}
	if permitted {
		var err error
		if f, err = f.Grant(id); err != nil {
			return File{}, err
		}
	} else {
		f.Permitted = slices.DeleteFunc(slices.Clone(f.Permitted), func(x ID) bool { return x == id })
	}
	if m.fixed {
		m.mu.Lock()
		m.file = f
		m.mu.Unlock()
		return m.File(), nil
	}
	if err := Save(m.dir, f); err != nil {
		return File{}, err
	}
	if err := m.Reload(); err != nil {
		return File{}, err
	}
	return m.File(), nil
}

// HostAllows reports the host grant for id.
func (m *Manager) HostAllows(id ID) bool { return m.allows(id) }

// File returns the host grants currently loaded.
func (m *Manager) File() File {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.file
	f.Permitted = slices.Clone(f.Permitted)
	f.Migration.GrantsFromState = slices.Clone(f.Migration.GrantsFromState)
	return f
}

func (m *Manager) allows(id ID) bool {
	m.mu.Lock()
	f := m.file
	m.mu.Unlock()
	return f.Allows(id)
}

// Reload reads the host file again. Existing routes are left as they are;
// a grant removed here does not by itself tear a route down. Grants from
// Options.Grants are kept: config.json changes apply on restart.
func (m *Manager) Reload() error {
	if m.fixed {
		return nil
	}
	f, err := Load(m.dir)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.file = f
	m.mu.Unlock()
	return nil
}

// ServeExposure opens every provider this request is allowed to use.
// Draft and private requests use local and, when both gates allow it, tailscale.
// Current public requests use tailscale-funnel, portal, zrok and
// cloudflare-quick the same way.
// A provider that fails is not replaced by another one.
func (m *Manager) ServeExposure(ctx context.Context, req ExposureRequest) (res ExposureResult, err error) {
	leave, err := m.enterSlug(ctx, req.Slug, false)
	if err != nil {
		return ExposureResult{}, err
	}
	defer leave()
	// Registered after leave so it runs before it: observe must write state
	// while the gate still excludes a concurrent StopSlug of this slug.
	defer m.observe(req, &res)
	if err := ctx.Err(); err != nil {
		return ExposureResult{}, err
	}
	if req.Slug == "" || req.Handler == nil {
		return ExposureResult{}, errors.New("provider: slug and handler are required")
	}
	switch req.Visibility {
	case "private", "public":
	default:
		return ExposureResult{}, fmt.Errorf("provider: visibility %q is not private or public", req.Visibility)
	}
	switch req.Audience {
	case AudienceDraft, AudienceCurrent:
	default:
		return ExposureResult{}, fmt.Errorf("provider: audience %q is not draft or current", req.Audience)
	}
	if req.Audience == AudienceDraft || req.Visibility == "private" {
		return m.servePrivate(ctx, req)
	}
	return m.servePublic(ctx, req)
}

func (m *Manager) configured(id ID) bool {
	if view, ok := backendViews[id]; ok {
		return view.configured(m)
	}
	return false
}

func (m *Manager) observe(req ExposureRequest, res *ExposureResult) {
	if req.Slug == "" || (req.Audience != AudienceCurrent && req.Audience != AudienceDraft) {
		return
	}
	for i := range res.Endpoints {
		ep := &res.Endpoints[i]
		ep.Configured = m.configured(ep.Provider)
		ep.Permitted = ep.Provider == Local || (m.allows(ep.Provider) && listed(req.Permitted, ep.Provider))
		ep.Ready = ep.State == stateReady || ep.State == "key-expiring"
		ep.Audience, ep.Host = req.Audience, requestHost(req)
	}
	m.mu.Lock()
	observed := make([]observedEndpoint, len(res.Endpoints))
	for i, ep := range res.Endpoints {
		_, registered := m.routes[key(req.Slug, req.Audience, ep.Provider, requestHost(req))]
		observed[i] = observedEndpoint{endpoint: ep, registered: registered}
	}
	m.states[stateKey(req.Slug, req.Audience, requestHost(req))] = observed
	m.mu.Unlock()
}

// ExposurePolicy binds approval to host permission and effective runtime
// configuration. A backend skipped by --portal=false is absent from this token.
// While a proxy provider is granted, the token names it and the template, but
// not the listener address, which changes no address an approval shows.
func (m *Manager) ExposurePolicy(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := m.Reload(); err != nil {
		return "", err
	}
	f := m.File()
	slices.Sort(f.Permitted)
	value := struct {
		Permitted         []ID   `json:"permitted"`
		PrivateBackend    string `json:"private_backend"`
		Tailscale, Portal bool
		Zrok              bool `json:",omitempty"`
		CFQuick           bool `json:",omitempty"`
		Netbird           bool `json:",omitempty"`
		Configuration     string
		Proxy             string `json:",omitempty"`
	}{f.Permitted, f.PrivateBackend, m.tailnet() != nil, m.portalNet() != nil, m.zrokNet() != nil && f.Allows(Zrok),
		m.quickNet() != nil && f.Allows(CFQuick), m.netbirdNet() != nil && (f.Allows(Netbird) || f.Allows(NetbirdExpose)), m.config(), m.proxyPolicy(f)}
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// proxyPolicy is the proxy part of the policy token: every granted kind
// and its template in effect, or "" while no proxy provider is granted.
func (m *Manager) proxyPolicy(f File) string {
	var parts []string
	for _, id := range []ID{Proxy, ProxyPublic} {
		if f.Allows(id) {
			template := ""
			if m.proxyTemplate != nil {
				template = m.proxyTemplate(id)
			}
			parts = append(parts, string(id)+":"+template)
		}
	}
	return strings.Join(parts, ";")
}

// ExposureStatus reports observed routes, refreshing backend readiness without
// changing permission or opening a new route.
func (m *Manager) ExposureStatus(ctx context.Context, slug string) (ExposureResult, error) {
	if err := ctx.Err(); err != nil {
		return ExposureResult{}, err
	}
	m.mu.Lock()
	var observedEndpoints []observedEndpoint
	for k, observed := range m.states {
		if strings.HasPrefix(k, slug+"\x00") {
			observedEndpoints = append(observedEndpoints, observed...)
		}
	}
	slices.SortFunc(observedEndpoints, func(a, b observedEndpoint) int {
		ae, be := a.endpoint, b.endpoint
		return strings.Compare(string(ae.Audience)+"\x00"+ae.Host+"\x00"+string(ae.Provider), string(be.Audience)+"\x00"+be.Host+"\x00"+string(be.Provider))
	})
	routes := make(map[string]route)
	for k, r := range m.routes {
		if r.slug == slug {
			routes[k] = *r
		}
	}
	m.mu.Unlock()
	endpoints := make([]ExposureEndpoint, len(observedEndpoints))
	for i, observed := range observedEndpoints {
		r, ok := routes[key(slug, observed.endpoint.Audience, observed.endpoint.Provider, observed.endpoint.Host)]
		ep := m.refreshed(observed, r, ok)
		permitted := ep.Permitted
		if m.permission != nil && ep.Provider != Local {
			var err error
			permitted, err = m.permission(ctx, slug, ep.Provider)
			if err != nil {
				return ExposureResult{}, err
			}
		}
		ep.Permitted = permitted && m.allows(ep.Provider)
		ep.Ready = ep.State == stateReady || ep.State == "key-expiring"
		endpoints[i] = ep
	}
	if endpoints == nil {
		endpoints = []ExposureEndpoint{}
	}
	return ExposureResult{Endpoints: endpoints}, nil
}

// refreshed returns an observed endpoint with its current URL, state and
// detail: from its backend's in-memory Status while its route r is registered
// (routed), "stopped" once a registered route is gone, else as observed. It
// does not consult the permission callback.
func (m *Manager) refreshed(observed observedEndpoint, r route, routed bool) ExposureEndpoint {
	ep := observed.endpoint
	if routed {
		var fresh ExposureEndpoint
		if view, ok := backendViews[ep.Provider]; ok {
			if view.missingDetail == "" || view.configured(m) {
				fresh = view.view(m, ep.Provider, r.host)
			} else {
				fresh = ExposureEndpoint{Provider: ep.Provider, State: stateUnavailable, Detail: view.missingDetail}
			}
		}
		ep.URL, ep.State, ep.Detail = fresh.URL, fresh.State, fresh.Detail
	} else if observed.registered {
		ep.URL, ep.State, ep.Detail = "", stateStopped, "route stopped"
	}
	return ep
}

// EndpointCount is the number of observed route endpoints of one provider in
// one state.
type EndpointCount struct {
	Provider ID
	State    string
	N        int
}

// EndpointStates counts every observed route endpoint, of every flat, draft
// and current, by provider and current state. The state is the one
// ExposureStatus reports, computed from each backend's in-memory Status; the
// per-flat permission callback is not consulted, so it never reads the store.
// It opens and changes no route. The result is sorted by provider and state.
func (m *Manager) EndpointStates() []EndpointCount {
	type item struct {
		observed observedEndpoint
		r        route
		routed   bool
	}
	m.mu.Lock()
	var items []item
	for k, observed := range m.states {
		for _, o := range observed {
			// k is the endpoint's stateKey, so k plus its provider is its route key.
			r, ok := m.routes[k+"\x00"+string(o.endpoint.Provider)]
			it := item{observed: o, routed: ok}
			if ok {
				it.r = *r
			}
			items = append(items, it)
		}
	}
	m.mu.Unlock()
	type pair struct {
		provider ID
		state    string
	}
	counts := map[pair]int{}
	for _, it := range items {
		ep := m.refreshed(it.observed, it.r, it.routed)
		counts[pair{ep.Provider, ep.State}]++
	}
	out := make([]EndpointCount, 0, len(counts))
	for p, n := range counts {
		out = append(out, EndpointCount{Provider: p.provider, State: p.state, N: n})
	}
	slices.SortFunc(out, func(a, b EndpointCount) int {
		if c := strings.Compare(string(a.Provider), string(b.Provider)); c != 0 {
			return c
		}
		return strings.Compare(a.State, b.State)
	})
	return out
}

// HostStatus separates backend configuration and host permission from a flat's
// opt-in and actual route readiness. Setup alone never opens a route.
func (m *Manager) HostStatus() []ExposureEndpoint {
	f := m.File()
	out := make([]ExposureEndpoint, 0, 10)
	for _, id := range []ID{Local, Tailscale, Funnel, Portal, Zrok, CFQuick, Netbird, NetbirdExpose, Proxy, ProxyPublic} {
		configured := m.configured(id)
		detail := "backend is not configured for this process"
		if configured {
			detail = "backend configured; route readiness is reported per flat"
		}
		out = append(out, ExposureEndpoint{Provider: id, Configured: configured,
			Permitted: f.Allows(id), State: stateUnavailable, Detail: detail})
	}
	return out
}

func (m *Manager) servePrivate(ctx context.Context, req ExposureRequest) (ExposureResult, error) {
	var eps []ExposureEndpoint
	var errs []error
	ep, err := m.openLocal(ctx, req)
	eps, errs = collectOpen(eps, errs, ep, err)
	if listed(req.Permitted, Tailscale) {
		ep, err := m.openTailscale(ctx, req)
		eps, errs = collectOpen(eps, errs, ep, err)
	}
	// Previews are throwaway hosts; NetBird gives them no peer or port.
	if listed(req.Permitted, Netbird) && !req.Ephemeral {
		ep, err := m.openNetbird(ctx, req)
		eps, errs = collectOpen(eps, errs, ep, err)
	}
	if listed(req.Permitted, Proxy) {
		ep, err := m.openProxy(ctx, req, Proxy)
		eps, errs = collectOpen(eps, errs, ep, err)
	}
	for _, id := range publicIDs {
		if listed(req.Permitted, id) {
			eps = append(eps, refused(id, "drafts and private routes cannot use a public provider"))
			errs = append(errs, fmt.Errorf("%w: %s", ErrProviderNotPermitted, id))
		}
	}
	return ExposureResult{Endpoints: eps}, errors.Join(errs...)
}

func (m *Manager) servePublic(ctx context.Context, req ExposureRequest) (ExposureResult, error) {
	if req.Ephemeral {
		return ExposureResult{}, fmt.Errorf("%w: previews cannot use a public provider", ErrProviderNotPermitted)
	}
	var want []ID
	for _, id := range publicIDs {
		if listed(req.Permitted, id) {
			want = append(want, id)
		}
	}
	if len(want) == 0 {
		return ExposureResult{}, fmt.Errorf("%w: public visibility has no permitted public provider", ErrProviderNotPermitted)
	}
	var eps []ExposureEndpoint
	var errs []error
	// Public current versions retain their independent Private route, including
	// on restart when this manager has no previously tracked Local listener.
	privateReq := req
	if req.PrivateHandler != nil {
		privateReq.Handler = req.PrivateHandler
	}
	private, privateErr := m.retainPrivate(ctx, privateReq, Local)
	eps, errs = collectOpen(eps, errs, private, privateErr)
	if listed(req.Permitted, Tailscale) {
		tail, err := m.retainPrivate(ctx, privateReq, Tailscale)
		eps, errs = collectOpen(eps, errs, tail, err)
	}
	if listed(req.Permitted, Netbird) {
		mesh, err := m.retainPrivate(ctx, privateReq, Netbird)
		eps, errs = collectOpen(eps, errs, mesh, err)
	}
	var proxyErr error
	if listed(req.Permitted, Proxy) {
		proxy, err := m.retainPrivate(ctx, privateReq, Proxy)
		eps = append(eps, proxy)
		proxyErr = err
	}
	opened := 0
	var refusals []error // routes that portal.require_auth refuses, which fail no other provider
	for _, id := range want {
		ep, err := m.openPublic(ctx, req, id)
		eps, errs = collectOpen(eps, errs, ep, err)
		if err == nil && core.PortalAuthRefusal(ep) {
			refusals = append(refusals, &core.PortalAuthError{Detail: ep.Detail})
			continue
		}
		if err == nil && (ep.State == stateReady || ep.State == stateStarting || ep.State == "needs-login" || ep.State == "key-expiring") {
			opened++
			if id == ProxyPublic && errors.Is(proxyErr, core.ErrProviderNotReady) {
				proxyErr = nil
			}
		}
	}
	if proxyErr != nil {
		errs = append(errs, proxyErr)
	}
	if opened == 0 {
		// When no public route opens, the refusal is the reason, with the text that names the next action.
		errs = append(errs, refusals...)
		if len(errs) == 0 {
			errs = append(errs, fmt.Errorf("%w: no public route opened", ErrProviderNotPermitted))
		}
		return ExposureResult{Endpoints: eps}, errors.Join(errs...)
	}
	// A sibling that was itself permitted may be up while another failed.
	// The error stays attached so the caller can see the failure; nothing
	// unpermitted was started in its place. The only exception is the retained
	// private proxy failure dropped above: only an opened public proxy makes
	// its private sibling's bind failure nonfatal, and that endpoint still
	// reports it.
	return ExposureResult{Endpoints: eps}, errors.Join(errs...)
}

func (m *Manager) retainPrivate(ctx context.Context, req ExposureRequest, id ID) (ExposureEndpoint, error) {
	m.mu.Lock()
	r := m.routes[key(req.Slug, req.Audience, id, requestHost(req))]
	var host string
	if r != nil {
		host = r.host
	}
	m.mu.Unlock()
	if host != "" {
		switch id {
		case Local:
			return fromStatus(Local, m.local.Status(), host, m.local.URL(host)), nil
		case Netbird:
			if n := m.netbirdNet(); n != nil {
				return fromStatus(Netbird, n.PrivateStatus(), host, n.PrivateURL(host)), nil
			}
			return refused(Netbird, "netbird is not configured"), fmt.Errorf("%w: netbird", ErrNotConfigured)
		case Proxy:
			if p := m.proxyNet(Proxy); p != nil {
				return fromStatus(Proxy, p.Status(), host, p.URL(host)), nil
			}
			return refused(Proxy, "the reverse proxy is not configured"), fmt.Errorf("%w: proxy", ErrNotConfigured)
		}
		return fromStatus(Tailscale, m.tailnet().Status(), host, m.tailnet().URL(host)), nil
	}
	switch id {
	case Local:
		return m.openLocal(ctx, req)
	case Netbird:
		return m.openNetbird(ctx, req)
	case Proxy:
		return m.openProxy(ctx, req, Proxy)
	}
	return m.openTailscale(ctx, req)
}

func (m *Manager) openLocal(ctx context.Context, req ExposureRequest) (ExposureEndpoint, error) {
	host := requestHost(req)
	url, err := m.local.Serve(ctx, host, tagged(Local, req.Handler), req.Ephemeral)
	if err != nil {
		return openFailed(Local, err)
	}
	return m.finishOpen(req, Local, host, url, m.local.Status()), nil
}

func (m *Manager) openTailscale(ctx context.Context, req ExposureRequest) (ExposureEndpoint, error) {
	if !m.allows(Tailscale) {
		return refused(Tailscale, "host permission absent"), fmt.Errorf("%w: tailscale", ErrProviderNotPermitted)
	}
	if m.tailnet() == nil {
		return refused(Tailscale, "tailscale is permitted but not configured"), fmt.Errorf("%w: tailscale", ErrNotConfigured)
	}
	host := requestHost(req)
	url, err := m.tailnet().Serve(ctx, host, tagged(Tailscale, req.Handler), req.Ephemeral)
	if err != nil {
		return openFailed(Tailscale, err)
	}
	return m.finishOpen(req, Tailscale, host, url, m.tailnet().Status()), nil
}

func (m *Manager) openNetbird(ctx context.Context, req ExposureRequest) (ExposureEndpoint, error) {
	if !m.allows(Netbird) {
		return refused(Netbird, "host permission absent"), fmt.Errorf("%w: netbird", ErrProviderNotPermitted)
	}
	n := m.netbirdNet()
	if n == nil {
		return unconfiguredRefusal(Netbird, "netbird is permitted but not configured", "netbird")
	}
	host := requestHost(req)
	url, err := n.ServePrivate(ctx, host, tagged(Netbird, req.Handler))
	if err != nil {
		return serveFailed(Netbird, "netbird", err)
	}
	return m.finishOpen(req, Netbird, host, url, n.PrivateStatus()), nil
}

// openProxy serves req on the reverse proxy listener as provider id: the
// Private handler for proxy, the Public one for proxy-public. Flats cannot
// see the proxy itself, so a registered route is ready at once.
func (m *Manager) openProxy(ctx context.Context, req ExposureRequest, id ID) (ExposureEndpoint, error) {
	if !m.allows(id) {
		return refused(id, "host permission absent"), fmt.Errorf("%w: %s", ErrProviderNotPermitted, id)
	}
	// Hold the open against DetachProxy from Serve through registration.
	m.xmu.RLock()
	defer m.xmu.RUnlock()
	p := m.proxyNet(id)
	if p == nil {
		return unconfiguredRefusal(id, "the reverse proxy is permitted but not configured", string(id))
	}
	host := requestHost(req)
	url, err := p.Serve(ctx, host, tagged(id, req.Handler))
	if err != nil {
		return serveFailed(id, string(id), err)
	}
	return m.finishOpen(req, id, host, url, p.Status()), nil
}

func (m *Manager) openPublic(ctx context.Context, req ExposureRequest, id ID) (ExposureEndpoint, error) {
	if !m.allows(id) {
		return refused(id, "host permission absent"), fmt.Errorf("%w: %s", ErrProviderNotPermitted, id)
	}
	switch id {
	case Funnel:
		if m.tailnet() == nil {
			return unconfiguredRefusal(Funnel, "funnel is permitted but tailscale is not configured", "tailscale-funnel")
		}
		host := requestHost(req)
		pending, err := m.hasPendingTailnet(req.Slug, host)
		if err != nil {
			return ExposureEndpoint{Provider: Funnel, State: stateError, Detail: err.Error()}, fmt.Errorf("%w: tailscale-funnel cleanup state: %w", core.ErrProviderNotReady, err)
		}
		if pending {
			if err := m.tailnet().Stop(host); err != nil {
				return ExposureEndpoint{Provider: Funnel, State: stateError, Detail: "previous Funnel identity retirement is still pending: " + err.Error()}, fmt.Errorf("%w: tailscale-funnel cleanup: %w", core.ErrProviderNotReady, err)
			}
			if err := m.clearPendingTailnet(req.Slug, host); err != nil {
				return ExposureEndpoint{Provider: Funnel, State: stateError, Detail: err.Error()}, fmt.Errorf("%w: tailscale-funnel cleanup record: %w", core.ErrProviderNotReady, err)
			}
		}
		url, err := m.tailnet().ServeFunnel(ctx, host, tagged(Funnel, req.Handler))
		if err != nil {
			return serveFailed(Funnel, "tailscale-funnel", err)
		}
		m.track(req, Funnel, host)
		ep := m.tailnet().FunnelState(host)
		ep.Provider = Funnel
		if ep.URL == "" {
			ep.URL = url
		}
		if ep.State == "" {
			ep.State = stateStarting
		}
		return ep, nil
	case Portal:
		p := m.portalNet()
		if p == nil {
			return unconfiguredRefusal(Portal, "portal is permitted but not configured", "portal")
		}
		url, err := m.servePortal(ctx, p, req)
		if aerr := (*core.PortalAuthError)(nil); errors.As(err, &aerr) && aerr.StopErr == nil {
			// portal.require_auth refuses the route (docs/spec/portal-require-auth.md, decision 5): the endpoint shows
			// the refusal, and the open is not a failure of the other public providers of the flat. servePublic
			// reports it when no other public route opens. A stop that is not confirmed is a failure, as for a gate.
			return ExposureEndpoint{Provider: Portal, State: stateUnavailable, Detail: aerr.Error()}, nil
		}
		if err != nil {
			return serveFailed(Portal, "portal", err)
		}
		return m.finishOpen(req, Portal, req.Slug, url, p.Status()), nil
	case Zrok:
		// Hold the open against DetachZrok from Serve through registration,
		// so a backend is never detached under an open that will register.
		m.zmu.RLock()
		defer m.zmu.RUnlock()
		z := m.zrokNet()
		if z == nil {
			return unconfiguredRefusal(Zrok, "zrok is permitted but not configured", "zrok")
		}
		url, err := z.Serve(ctx, req.Slug, tagged(Zrok, req.Handler))
		if err != nil {
			return serveFailed(Zrok, "zrok", err)
		}
		return m.finishOpen(req, Zrok, req.Slug, url, z.Status()), nil
	case CFQuick:
		q := m.quickNet()
		if q == nil {
			return unconfiguredRefusal(CFQuick, "cloudflare-quick is permitted but not configured", "cloudflare-quick")
		}
		url, err := q.Serve(ctx, req.Slug, tagged(CFQuick, req.Handler))
		if err != nil {
			return serveFailed(CFQuick, "cloudflare-quick", err)
		}
		return m.finishOpen(req, CFQuick, req.Slug, url, q.Status()), nil
	case NetbirdExpose:
		n := m.netbirdNet()
		if n == nil {
			return unconfiguredRefusal(NetbirdExpose, "netbird is permitted but not configured", "netbird-expose")
		}
		url, err := n.ServePublic(ctx, req.Slug, tagged(NetbirdExpose, req.Handler))
		if err != nil {
			return serveFailed(NetbirdExpose, "netbird-expose", err)
		}
		return m.finishOpen(req, NetbirdExpose, req.Slug, url, n.PublicStatus()), nil
	case ProxyPublic:
		return m.openProxy(ctx, req, ProxyPublic)
	default:
		return refused(id, "not a public provider"), fmt.Errorf("%w: %s", ErrProviderNotPermitted, id)
	}
}

// servePortal opens the Portal route of req with the sign-in that it carries
// (docs/spec/portal-sign-in.md, rule 38). A backend that cannot run the gate
// never serves a flat with sign-in on: its route stops instead (rule 35). A
// route that a failed gate stopped is forgotten, so its endpoint shows the
// failure and no later stop waits for it.
func (m *Manager) servePortal(ctx context.Context, p PortalNet, req ExposureRequest) (string, error) {
	h := tagged(Portal, req.Handler)
	var url string
	var err error
	switch g, ok := p.(SignInPortalNet); {
	case ok:
		url, err = g.ServeSignIn(ctx, req.Slug, h, req.Hidden, req.SignIn)
	case req.SignIn.On():
		gerr := &core.SignInGateError{Reason: "this Portal backend cannot run a sign-in gate"}
		if m.hasRoute(req.Slug, req.Slug, Portal) {
			gerr.StopErr = p.Stop(req.Slug)
		}
		err = gerr
	case req.SignIn.Refused():
		// portal.require_auth: a backend without the gate refuses too (docs/spec/portal-require-auth.md, rule 9).
		aerr := &core.PortalAuthError{Detail: req.SignIn.Refuse}
		if m.hasRoute(req.Slug, req.Slug, Portal) {
			aerr.StopErr = p.Stop(req.Slug)
		}
		err = aerr
	default:
		url, err = p.Serve(ctx, req.Slug, h, req.Hidden)
	}
	if gerr := (*core.SignInGateError)(nil); errors.As(err, &gerr) && gerr.StopErr == nil {
		m.forgetRoutes(req.Slug, req.Slug, Portal)
	}
	if aerr := (*core.PortalAuthError)(nil); errors.As(err, &aerr) && aerr.StopErr == nil {
		m.forgetRoutes(req.Slug, req.Slug, Portal)
	}
	return url, err
}

// SignInPortalNet is a Portal backend that runs the sign-in gate
// (docs/spec/portal-sign-in.md, rules 33 to 40). portal.Net is one.
type SignInPortalNet interface {
	PortalNet
	core.SignInPublicNet
}

// RenewPortalIdentity gives the Portal identity of slug a new token secret
// (rules 41, 42 and 54). Without a backend that runs the gate it renews the
// identity file in the Portal folder, which a backend reads at its next
// start, so a deletion while Portal is off still ends the links of the flat.
func (m *Manager) RenewPortalIdentity(ctx context.Context, slug string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if g, ok := m.portalNet().(SignInPortalNet); ok {
		return g.RenewPortalIdentity(ctx, slug)
	}
	return portal.RenewTokenSecretFile(m.portalDir, slug)
}

// IssuePortalCredential makes an access link of the Portal route of slug
// (rule 51).
func (m *Manager) IssuePortalCredential(ctx context.Context, slug, subject string, expiresAt time.Time) (core.PortalCredential, error) {
	if g, ok := m.portalNet().(SignInPortalNet); ok {
		return g.IssuePortalCredential(ctx, slug, subject, expiresAt)
	}
	return core.PortalCredential{}, core.ErrNoPortalRoute
}

// PortalHosts returns the host names that the Portal route of slug answers
// (rule 34), nil without a route.
func (m *Manager) PortalHosts(slug string) []string {
	if g, ok := m.portalNet().(SignInPortalNet); ok {
		return g.PortalHosts(slug)
	}
	return nil
}

// FailPortalGate stops the Portal route of slug as servePortal stops one whose
// gate cannot be built (rule 35). A stopped route is forgotten, and its
// endpoint shows the reason as the endpoint of an open whose gate failed does.
//
// It changes the route records of slug without enterSlug, so the lock of the
// flat in core orders it with the opens and the retirements of the slug: its
// callers, closePortal and requireAuthStopPortal in core, hold that lock. A new
// caller without that lock must enter the slug first.
func (m *Manager) FailPortalGate(ctx context.Context, slug, reason string) error {
	p := m.portalNet()
	if p == nil {
		return nil
	}
	var err error
	switch g, ok := p.(SignInPortalNet); {
	case ok:
		err = g.FailPortalGate(ctx, slug, reason)
	case m.hasRoute(slug, slug, Portal):
		err = &core.SignInGateError{Reason: reason, StopErr: p.Stop(slug)}
	}
	if gerr := (*core.SignInGateError)(nil); errors.As(err, &gerr) && gerr.StopErr == nil {
		m.forgetRoutes(slug, slug, Portal)
		ep := ExposureEndpoint{Provider: Portal, State: stateError, Detail: err.Error(), Configured: m.configured(Portal), Audience: AudienceCurrent, Host: slug}
		m.mu.Lock()
		m.pruneStateLocked(slug, AudienceCurrent, slug, Portal)
		k := stateKey(slug, AudienceCurrent, slug)
		m.states[k] = append(slices.Clone(m.states[k]), observedEndpoint{endpoint: ep})
		m.mu.Unlock()
	}
	return err
}

var _ core.LifecycleSignInNet = (*Manager)(nil)

// tagged marks every request h serves with the provider id it arrived on.
func tagged(id ID, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(core.WithRouteProvider(r.Context(), id)))
	})
}

// publicIDs are the public providers, in the order requests open them.
var publicIDs = []ID{Funnel, Portal, Zrok, CFQuick, NetbirdExpose, ProxyPublic}

type retirementMarker struct {
	slug string
	host string
}

var retirementComponentRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func newRetirementMarker(slug, host string) (retirementMarker, error) {
	for label, value := range map[string]string{"slug": slug, "host": host} {
		if value == "" || value == "." || value == ".." || !filepath.IsLocal(value) ||
			strings.ContainsAny(value, `/\`) || strings.Contains(value, "..") || filepath.Base(value) != value ||
			!retirementComponentRE.MatchString(value) {
			return retirementMarker{}, fmt.Errorf("provider: invalid retirement %s %q", label, value)
		}
	}
	return retirementMarker{slug: slug, host: host}, nil
}

func (r retirementMarker) name() string { return filepath.Join(r.slug, r.host) }

func (m *Manager) openRetirementRoot(create bool) (*os.Root, error) {
	parent, name := filepath.Dir(m.retirementDir), filepath.Base(m.retirementDir)
	parentRoot, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	defer parentRoot.Close()
	if create {
		if err := parentRoot.MkdirAll(name, 0o700); err != nil {
			return nil, err
		}
	}
	info, err := parentRoot.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("provider: retirement root is not a directory")
	}
	return parentRoot.OpenRoot(name)
}

func (m *Manager) markPendingTailnet(slug, host string) error {
	marker, err := newRetirementMarker(slug, host)
	if err != nil {
		return err
	}
	root, err := m.openRetirementRoot(true)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(marker.slug, 0o700); err != nil {
		return err
	}
	if info, err := root.Lstat(marker.slug); err != nil {
		return err
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("provider: retirement slug %q is not a directory", marker.slug)
	}
	f, err := root.OpenFile(marker.name(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if !os.IsExist(err) {
			return err
		}
		info, statErr := root.Lstat(marker.name())
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("provider: retirement marker %q is not a regular file", marker.name())
		}
	} else if err := f.Close(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	hosts := m.pendingTailnet[slug]
	if hosts == nil {
		hosts = map[string]struct{}{}
		m.pendingTailnet[slug] = hosts
	}
	hosts[host] = struct{}{}
	return nil
}

func (m *Manager) clearPendingTailnet(slug, host string) error {
	marker, err := newRetirementMarker(slug, host)
	if err != nil {
		return err
	}
	root, err := m.openRetirementRoot(false)
	if err == nil {
		if err := root.Remove(marker.name()); err != nil && !os.IsNotExist(err) {
			root.Close()
			return err
		}
		_ = root.Remove(marker.slug)
		if err := root.Close(); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	hosts := m.pendingTailnet[slug]
	delete(hosts, host)
	if len(hosts) == 0 {
		delete(m.pendingTailnet, slug)
	}
	return nil
}

func (m *Manager) hasPendingTailnet(slug, host string) (bool, error) {
	m.mu.Lock()
	_, ok := m.pendingTailnet[slug][host]
	m.mu.Unlock()
	if ok {
		return true, nil
	}
	marker, err := newRetirementMarker(slug, host)
	if err != nil {
		return false, err
	}
	root, err := m.openRetirementRoot(false)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer root.Close()
	info, err := root.Lstat(marker.name())
	if err == nil {
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("provider: retirement marker %q is not a regular file", marker.name())
		}
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (m *Manager) pendingTailnetHosts(slug string) ([]string, error) {
	if _, err := newRetirementMarker(slug, "host"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	set := make(map[string]struct{}, len(m.pendingTailnet[slug]))
	for host := range m.pendingTailnet[slug] {
		set[host] = struct{}{}
	}
	m.mu.Unlock()
	root, err := m.openRetirementRoot(false)
	if os.IsNotExist(err) {
		return sortedKeys(set), nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(slug)
	if os.IsNotExist(err) {
		return sortedKeys(set), nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("provider: retirement slug %q is not a directory", slug)
	}
	dir, err := root.Open(slug)
	if err != nil {
		return nil, err
	}
	entries, err := dir.ReadDir(-1)
	closeErr := dir.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("provider: retirement marker %q is not a regular file", filepath.Join(slug, entry.Name()))
		}
		if _, err := newRetirementMarker(slug, entry.Name()); err != nil {
			return nil, err
		}
		set[entry.Name()] = struct{}{}
	}
	return sortedKeys(set), nil
}

func sortedKeys(set map[string]struct{}) []string {
	hosts := make([]string, 0, len(set))
	for host := range set {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	return hosts
}

// StopPublicRoutes closes Funnel, Portal, zrok, quick tunnels, NetBird Expose
// and the public reverse proxy for slug. Local and private routes for that
// slug keep serving. Listener stop failures are Unconfirmed
// and stay tracked. Once Funnel is confirmed closed, a failed node retirement
// is retained separately for StopSlug or a later Funnel activation to retry;
// it does not mean the public route remains reachable.
func (m *Manager) StopPublicRoutes(ctx context.Context, slug string) (PublicStopResult, error) {
	funnelHost, hadFunnel := m.routeHost(slug, Funnel)
	_, hadPortal := m.routeHost(slug, Portal)
	_, hadZrok := m.routeHost(slug, Zrok)
	_, hadQuick := m.routeHost(slug, CFQuick)
	_, hadExpose := m.routeHost(slug, NetbirdExpose)
	proxyHost, hadProxy := m.routeHost(slug, ProxyPublic)
	var res PublicStopResult
	if hadFunnel {
		if m.tailnet() == nil {
			res.Unconfirmed = append(res.Unconfirmed, Funnel)
		} else {
			sharedPrivate := m.hasRoute(slug, funnelHost, Tailscale)
			marked := sharedPrivate
			if !sharedPrivate {
				// Persist the non-public cleanup obligation before changing the
				// listener. A local durability failure leaves the public route up.
				marked = m.markPendingTailnet(slug, funnelHost) == nil
			}
			if !marked {
				res.Unconfirmed = append(res.Unconfirmed, Funnel)
			} else if err := m.tailnet().StopFunnel(funnelHost); err != nil {
				if !sharedPrivate {
					_ = m.clearPendingTailnet(slug, funnelHost)
				}
				res.Unconfirmed = append(res.Unconfirmed, Funnel)
			} else if st := m.tailnet().FunnelState(funnelHost); st.State == stateReady || st.State == stateStarting {
				if !sharedPrivate {
					_ = m.clearPendingTailnet(slug, funnelHost)
				}
				res.Unconfirmed = append(res.Unconfirmed, Funnel)
			} else {
				m.dropRoute(slug, Funnel)
				m.pruneState(slug, Funnel)
				res.Stopped = append(res.Stopped, Funnel)
				if !sharedPrivate && ctx.Err() == nil {
					// Funnel is already unreachable. Identity retirement is a separate
					// cleanup obligation: failure retains the durable marker but does
					// not claim public access is still live.
					if err := m.tailnet().Stop(funnelHost); err == nil {
						_ = m.clearPendingTailnet(slug, funnelHost)
					}
				}
			}
		}
	}
	if hadPortal {
		m.stopRoutedPublic(&res, slug, slug, Portal, func() error {
			p := m.portalNet()
			if p == nil {
				return ErrNotConfigured
			}
			return p.Stop(slug)
		})
	}
	switch z := m.zrokNet(); {
	case hadZrok && z == nil:
		res.Unconfirmed = append(res.Unconfirmed, Zrok)
	case z == nil:
	case z.Stop(slug) != nil:
		// Also without a route: a failed open may have left a share the
		// backend has to settle, such as one whose creation response was lost.
		res.Unconfirmed = append(res.Unconfirmed, Zrok)
	case hadZrok:
		m.dropRoute(slug, Zrok)
		m.pruneState(slug, Zrok)
		res.Stopped = append(res.Stopped, Zrok)
	}
	if hadQuick {
		m.stopRoutedPublic(&res, slug, slug, CFQuick, func() error {
			q := m.quickNet()
			if q == nil {
				return ErrNotConfigured
			}
			return q.Stop(slug)
		})
	}
	switch n := m.netbirdNet(); {
	case hadExpose && n == nil:
		res.Unconfirmed = append(res.Unconfirmed, NetbirdExpose)
	case n == nil:
	case n.StopPublic(slug) != nil:
		// Also without a route: a failed open may have left an expose session.
		res.Unconfirmed = append(res.Unconfirmed, NetbirdExpose)
	case hadExpose:
		m.dropRoute(slug, NetbirdExpose)
		m.pruneState(slug, NetbirdExpose)
		res.Stopped = append(res.Stopped, NetbirdExpose)
	}
	// The listener is local: a route is gone once it leaves the route map.
	if hadProxy {
		m.stopRoutedPublic(&res, slug, proxyHost, ProxyPublic, func() error {
			p := m.proxyNet(ProxyPublic)
			if p == nil {
				return ErrNotConfigured
			}
			return p.Stop(proxyHost)
		})
	}
	if res.Stopped == nil {
		res.Stopped = []ID{}
	}
	if res.Unconfirmed == nil {
		res.Unconfirmed = []ID{}
	}
	return res, nil
}

// SetPortalHidden changes the relay listing of slug's registered Portal
// route at once. Without one it does nothing; the next public Serve carries
// the listing in its request.
func (m *Manager) SetPortalHidden(slug string, hidden bool) error {
	p := m.portalNet()
	if p == nil || !m.hasRoute(slug, slug, Portal) {
		return nil
	}
	return p.SetHidden(slug, hidden)
}

var _ core.LifecycleListingNet = (*Manager)(nil)

func (m *Manager) hasRoute(slug, host string, id ID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.routes {
		if r.slug == slug && r.host == host && r.provider == id {
			return true
		}
	}
	return false
}

// hasFunnelRoute reports whether host still has a registered Funnel route.
func (m *Manager) hasFunnelRoute(host string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.routes {
		if r.host == host && r.provider == Funnel {
			return true
		}
	}
	return false
}

func (m *Manager) stopProxyHost(id ID, host string) error {
	p := m.proxyNet(id)
	if p == nil {
		return nil
	}
	if err := p.Stop(host); err != nil {
		return fmt.Errorf("%w: %s %s: %w", core.ErrPublicStopUnconfirmed, id, host, err)
	}
	return nil
}

// StopSlug authoritatively retires every registered route and tailnet node
// owned by slug. It is the delete/redirect-expiry operation: unlike
// StopPublicRoutes it retires Funnel-only nodes after their public listener is
// confirmed closed. Any failed route remains registered so the same process
// can retry without reporting false success.
func (m *Manager) StopSlug(ctx context.Context, slug string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Hold the retirement against this slug's opens for the whole run: an
	// open that has not yet registered either completes before the route
	// snapshot below (and is stopped by this retirement) or waits to
	// register after this returns as a fresh open. No route can register
	// between the two.
	leave, err := m.enterSlug(ctx, slug, true)
	if err != nil {
		return err
	}
	defer leave()
	m.mu.Lock()
	routes := make([]route, 0)
	for _, r := range m.routes {
		if r.slug == slug {
			routes = append(routes, *r)
		}
	}
	m.mu.Unlock()

	type hostRoutes struct {
		local, tailscale, funnel, portal, zrok, cfquick, netbird, expose, proxy, proxyPublic bool
	}
	byHost := make(map[string]*hostRoutes)
	// Current and redirect tsnet identities use the exact lifecycle slug as
	// their host. Include it even when a prior visibility transition or a
	// restart pruned every Funnel/Tailscale route record.
	byHost[slug] = new(hostRoutes)
	pendingHosts, err := m.pendingTailnetHosts(slug)
	if err != nil {
		return fmt.Errorf("provider: inspect pending tailnet retirement for %s: %w", slug, err)
	}
	for _, host := range pendingHosts {
		byHost[host] = new(hostRoutes)
	}
	for _, r := range routes {
		h := byHost[r.host]
		if h == nil {
			h = new(hostRoutes)
			byHost[r.host] = h
		}
		switch r.provider {
		case Local:
			h.local = true
		case Tailscale:
			h.tailscale = true
		case Funnel:
			h.funnel = true
		case Portal:
			h.portal = true
		case Zrok:
			h.zrok = true
		case CFQuick:
			h.cfquick = true
		case Netbird:
			h.netbird = true
		case NetbirdExpose:
			h.expose = true
		case Proxy:
			h.proxy = true
		case ProxyPublic:
			h.proxyPublic = true
		}
	}
	hosts := make([]string, 0, len(byHost))
	for host := range byHost {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)

	// Funnel listeners must be confirmed down before their shared node is
	// retired. Do this for every host before removing any registration or
	// Private Local route.
	var errs []error
	for _, host := range hosts {
		owned := byHost[host]
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if owned.funnel {
			if m.tailnet() == nil {
				errs = append(errs, fmt.Errorf("%w: funnel %s: %w", core.ErrPublicStopUnconfirmed, host, ErrNotConfigured))
			} else if err := m.tailnet().StopFunnel(host); err != nil {
				errs = append(errs, fmt.Errorf("%w: funnel %s: %w", core.ErrPublicStopUnconfirmed, host, err))
			} else if state := m.tailnet().FunnelState(host); state.State == stateReady || state.State == stateStarting {
				errs = append(errs, fmt.Errorf("%w: funnel %s teardown remains %s", core.ErrPublicStopUnconfirmed, host, state.State))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	// Retire every deterministic identity candidate, including persisted-only
	// state and tracked preview/alias hosts. Complete the whole node phase
	// before touching Local so a failed destructive operation leaves the flat
	// or redirect reachable for retry.
	for _, host := range hosts {
		owned := byHost[host]
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if m.tailnet() == nil {
			if owned.tailscale || owned.funnel {
				errs = append(errs, fmt.Errorf("tailscale %s: %w", host, ErrNotConfigured))
				continue
			}
			// No grant means no backend may contact control. Delete only the
			// deterministic local state so a later flat with this slug cannot
			// inherit the legacy identity.
			if err := tsnet.RemoveLocalState(m.tailscaleDir, host); err != nil {
				errs = append(errs, fmt.Errorf("tailscale %s local state: %w", host, err))
			} else if err := m.clearPendingTailnet(slug, host); err != nil {
				errs = append(errs, fmt.Errorf("tailscale %s cleanup record: %w", host, err))
			}
			continue
		}
		if err := m.tailnet().Stop(host); err != nil {
			errs = append(errs, fmt.Errorf("tailscale %s: %w", host, err))
		} else if err := m.clearPendingTailnet(slug, host); err != nil {
			errs = append(errs, fmt.Errorf("tailscale %s cleanup record: %w", host, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	for _, host := range hosts {
		owned := byHost[host]
		if !owned.portal {
			continue
		}
		if m.portalNet() == nil {
			errs = append(errs, fmt.Errorf("%w: portal %s: %w", core.ErrPublicStopUnconfirmed, host, ErrNotConfigured))
		} else if err := m.portalNet().Stop(host); err != nil {
			errs = append(errs, fmt.Errorf("%w: portal %s: %w", core.ErrPublicStopUnconfirmed, host, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	// zrok shares are retired with their names: a deleted flat or an
	// expired redirect does not keep its name reserved in the account. The
	// backend records every name it reserved, so a name kept while the flat
	// was private, after a restart or after its zrok permission was revoked
	// is released too. That release is a cleanup obligation, not a public
	// route: no share of it is bound.
	for _, host := range hosts {
		owned := byHost[host]
		z := m.zrokNet()
		if owned.zrok {
			if z == nil {
				errs = append(errs, fmt.Errorf("%w: zrok %s: %w", core.ErrPublicStopUnconfirmed, host, ErrNotConfigured))
			} else if err := z.Retire(host); err != nil {
				errs = append(errs, fmt.Errorf("%w: zrok %s: %w", core.ErrPublicStopUnconfirmed, host, err))
			}
			continue
		}
		var reserved bool
		var err error
		if z != nil {
			reserved, err = z.Reserved(host)
		} else {
			reserved, err = zrok.HasRecord(m.zrokDir, host)
		}
		switch {
		case err != nil:
			// Fail closed: an unreadable record may still name a reservation.
			errs = append(errs, fmt.Errorf("zrok name %s: inspect the record: %w", host, err))
		case reserved && z == nil:
			errs = append(errs, fmt.Errorf("zrok name %s is still reserved; turn zrok on so Flats can release it: %w", host, ErrNotConfigured))
		case reserved:
			if err := z.Retire(host); err != nil {
				errs = append(errs, fmt.Errorf("zrok name %s: %w", host, err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	// A quick tunnel is closed with its route; its record (the tunnel's
	// credentials) is deleted even when the provider is off or the flat
	// was private, so a deleted flat leaves no credentials behind.
	for _, host := range hosts {
		owned := byHost[host]
		q := m.quickNet()
		switch {
		case owned.cfquick && q == nil:
			errs = append(errs, fmt.Errorf("%w: cloudflare-quick %s: %w", core.ErrPublicStopUnconfirmed, host, ErrNotConfigured))
		case q != nil:
			if err := q.Retire(host); err != nil {
				errs = append(errs, fmt.Errorf("%w: cloudflare-quick %s: %w", core.ErrPublicStopUnconfirmed, host, err))
			}
		default:
			if err := cfquick.RemoveRecord(m.cfquickDir, host); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	// NetBird ports are retired with the flat: a deleted flat or an expired
	// redirect does not keep a port or an expose session. The backend records
	// its ports, so retiring a host it never served is a no-op.
	for _, host := range hosts {
		owned := byHost[host]
		n := m.netbirdNet()
		if n == nil {
			if owned.netbird || owned.expose {
				errs = append(errs, fmt.Errorf("%w: netbird %s: %w", core.ErrPublicStopUnconfirmed, host, ErrNotConfigured))
			} else if d, err := LinkedNetbird(); err == nil {
				// No backend runs, but an earlier run may have recorded ports.
				if err := d.RetireStored(m.netbirdDir, host); err != nil {
					errs = append(errs, fmt.Errorf("netbird %s: release the recorded ports: %w", host, err))
				}
			}
			continue
		}
		if err := n.RetirePublic(host); err != nil {
			errs = append(errs, fmt.Errorf("%w: netbird-expose %s: %w", core.ErrPublicStopUnconfirmed, host, err))
			continue
		}
		if err := n.RetirePrivate(host); err != nil {
			errs = append(errs, fmt.Errorf("netbird %s: %w", host, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	// Reverse proxy routes have no remote side and no state on disk.
	for _, host := range hosts {
		if byHost[host].proxy {
			errs = append(errs, m.stopProxyHost(Proxy, host))
		}
		if byHost[host].proxyPublic {
			errs = append(errs, m.stopProxyHost(ProxyPublic, host))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	for _, host := range hosts {
		m.forgetRoutes(slug, host, Tailscale, Funnel, Portal, Zrok, CFQuick, Netbird, NetbirdExpose, Proxy, ProxyPublic)
	}
	for _, host := range hosts {
		owned := byHost[host]
		if !owned.local {
			continue
		}
		if err := m.local.Stop(host); err != nil {
			errs = append(errs, fmt.Errorf("local %s: %w", host, err))
		} else {
			m.forgetRoutes(slug, host, Local)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) forgetRoutes(slug, host string, providers ...ID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, r := range m.routes {
		if r.slug != slug || r.host != host || !slices.Contains(providers, r.provider) {
			continue
		}
		delete(m.routes, k)
		m.pruneStateLocked(r.slug, r.audience, r.host, r.provider)
	}
}

// StopProviderRoutes stops only Private Tailscale, NetBird and reverse proxy
// registrations owned by slug. Successful stops are forgotten; failed
// registrations remain available for retry.
func (m *Manager) StopProviderRoutes(ctx context.Context, slug string, id ID) error {
	if id != Tailscale && id != Netbird && id != Proxy {
		return fmt.Errorf("unsupported private provider stop: %s", id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	routes := make(map[string]route)
	for k, r := range m.routes {
		if r.slug == slug && r.provider == id {
			routes[k] = *r
		}
	}
	m.mu.Unlock()
	var errs []error
	for k, r := range routes {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if id == Netbird || id == Proxy {
			if err := m.stopPrivateBackend(id, r.host); err != nil {
				errs = append(errs, err)
				continue
			}
			m.forgetRegistration(k, r)
			continue
		}
		if m.tailnet() == nil {
			errs = append(errs, ErrNotConfigured)
			continue
		}
		var stopErr error
		if private, ok := m.tailnet().(interface{ StopPrivate(string) error }); ok {
			stopErr = private.StopPrivate(r.host)
		} else {
			// A legacy backend Stop may retire a shared Funnel node. Refuse rather
			// than silently altering the separately approved Public route.
			if m.hasFunnelRoute(r.host) {
				stopErr = errors.New("private-only teardown is unavailable; approve Private access to stop Funnel first")
			} else {
				stopErr = m.tailnet().Stop(r.host)
			}
		}
		if stopErr != nil {
			errs = append(errs, stopErr)
			continue
		}
		m.forgetRegistration(k, r)
	}
	return errors.Join(errs...)
}

var _ core.LifecycleProviderStopper = (*Manager)(nil)

// StopExposure removes private routes for this exact host. Failed
// stops stay tracked so cleanup can be retried without losing honest status.
func (m *Manager) StopExposure(ctx context.Context, host string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	routes := make(map[string]route)
	for k, r := range m.routes {
		if r.host == host && (r.provider == Local || r.provider == Tailscale || r.provider == Netbird || r.provider == Proxy) {
			routes[k] = *r
		}
	}
	m.mu.Unlock()
	var errs []error
	for k, r := range routes {
		var err error
		if r.provider == Local {
			err = m.local.Stop(host)
		} else if r.provider == Netbird || r.provider == Proxy {
			err = m.stopPrivateBackend(r.provider, host)
		} else if m.tailnet() != nil {
			err = m.tailnet().Stop(host)
		} else {
			err = ErrNotConfigured
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		m.forgetRegistration(k, r)
	}
	return errors.Join(errs...)
}

var _ core.LifecyclePreviewNet = (*Manager)(nil)

// Close forgets every registration this manager opened. The process owner
// closes the backends afterwards. In particular, it must not call Tailnet.Stop:
// that operation logs a node out and deletes its persistent identity, while a
// normal process shutdown must let Tailnet.Close preserve that identity.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.routes = map[string]*route{}
	m.states = map[string][]observedEndpoint{}
	m.pendingTailnet = map[string]map[string]struct{}{}
	m.mu.Unlock()
	return nil
}

// pruneState removes successfully stopped endpoints while retaining state for
// routes whose teardown is still unconfirmed. That keeps status honest without
// accumulating every preview or stopped route for the life of the process.
func (m *Manager) pruneState(slug string, id ID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, endpoints := range m.states {
		if !strings.HasPrefix(k, slug+"\x00") {
			continue
		}
		filtered := endpoints[:0]
		for _, observed := range endpoints {
			if observed.endpoint.Provider != id {
				filtered = append(filtered, observed)
			}
		}
		if len(filtered) == 0 {
			delete(m.states, k)
		} else {
			m.states[k] = slices.Clone(filtered)
		}
	}
}

func (m *Manager) pruneStateLocked(slug string, audience Audience, host string, id ID) {
	k := stateKey(slug, audience, host)
	endpoints := m.states[k]
	filtered := endpoints[:0]
	for _, observed := range endpoints {
		if observed.endpoint.Provider != id {
			filtered = append(filtered, observed)
		}
	}
	if len(filtered) == 0 {
		delete(m.states, k)
	} else {
		m.states[k] = slices.Clone(filtered)
	}
}

func (m *Manager) track(req ExposureRequest, id ID, host string) {
	m.mu.Lock()
	m.routes[key(req.Slug, req.Audience, id, requestHost(req))] = &route{
		slug: req.Slug, host: host, audience: req.Audience, provider: id,
	}
	m.mu.Unlock()
}

// take is the route-record peek/drop primitive: drop removes the record.
func (m *Manager) take(slug string, id ID, drop bool) (host string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, r := range m.routes {
		if r.slug == slug && r.provider == id {
			if drop {
				delete(m.routes, k)
			}
			return r.host, true
		}
	}
	return "", false
}

// routeHost reports whether id has a route for slug, with its host.
func (m *Manager) routeHost(slug string, id ID) (string, bool) { return m.take(slug, id, false) }

// dropRoute removes id's route record for slug after a confirmed stop.
func (m *Manager) dropRoute(slug string, id ID) (host string, ok bool) { return m.take(slug, id, true) }

func stateKey(slug string, audience Audience, host string) string {
	return slug + "\x00" + string(audience) + "\x00" + host
}

func key(slug string, audience Audience, id ID, host string) string {
	return stateKey(slug, audience, host) + "\x00" + string(id)
}

func requestHost(r ExposureRequest) string {
	if r.Host != "" {
		return r.Host
	}
	return r.Slug
}

func listed(ids []ID, id ID) bool {
	return slices.Contains(ids, id)
}

func refused(id ID, detail string) ExposureEndpoint {
	return ExposureEndpoint{Provider: id, State: stateUnavailable, Detail: detail}
}

func fromStatus(id ID, st core.NetStatus, host, url string) ExposureEndpoint {
	for _, h := range st.Hosts {
		if h.Host == host {
			ep := ExposureEndpoint{Provider: id, URL: h.URL, State: h.State, Detail: h.Detail}
			if ep.URL == "" {
				ep.URL = url
			}
			if ep.State == "" {
				ep.State = stateStarting
			}
			return ep
		}
	}
	state := stateStarting
	if url != "" && id == Local {
		state = stateReady
	}
	return ExposureEndpoint{Provider: id, URL: url, State: state}
}

// Compile-time checks for the real backends. Portal's and zrok's concrete
// types are assigned below; TSNet covers Funnel.
var (
	_ PortalNet              = (*portal.Net)(nil)
	_ SignInPortalNet        = (*portal.Net)(nil)
	_ ZrokNet                = (*zrok.Net)(nil)
	_ QuickNet               = (*cfquick.Net)(nil)
	_ Tailnet                = TSNet{}
	_ core.LifecycleNet      = (*Manager)(nil)
	_ core.LifecycleObserver = (*Manager)(nil)
)

// HasProviderRoute inspects registration rather than readiness: connecting or
// failed routes can still recover, so revocation must not persist over them.
// A confirmed-closed Funnel can also have a pending identity retirement. The
// visibility approval already authorized that cleanup, so a later permission
// revocation inspection retries it and refuses revocation until it confirms.
func (m *Manager) HasProviderRoute(ctx context.Context, slug string, id ID) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.mu.Lock()
	for _, r := range m.routes {
		if r.slug == slug && r.provider == id {
			m.mu.Unlock()
			return true, nil
		}
	}
	m.mu.Unlock()
	if id == Funnel {
		hosts, err := m.pendingTailnetHosts(slug)
		if err != nil {
			return false, err
		}
		sort.Strings(hosts)
		for _, host := range hosts {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if m.tailnet() == nil {
				return false, fmt.Errorf("pending Funnel identity %s: %w", host, ErrNotConfigured)
			}
			if err := m.tailnet().Stop(host); err != nil {
				return false, fmt.Errorf("pending Funnel identity %s: %w", host, err)
			}
			if err := m.clearPendingTailnet(slug, host); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

var _ core.LifecycleRouteInspector = (*Manager)(nil)
