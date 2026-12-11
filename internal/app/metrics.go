package app

import (
	"net/http"
	"slices"

	"github.com/gosuda/flats/internal/api"
	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
)

// metricsHandler runs inside the management HostGuard, which marks admitted
// external origins. A proxy connected over loopback remains external. After
// metrics.expose_on it checks the credential that a request sends; local is
// the local credential of the host, which /metrics refuses
// (docs/spec/built-in-auth.md, rules 6 and 49).
func metricsHandler(next http.Handler, cfg config.MetricsConfig, svc *core.Service, local string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && api.RefuseCrossSite(w, r) {
			return
		}
		access := "localhost"
		if api.ExternalOrigin(r.Context()) != "" {
			access = "external"
		} else if _, ok := consoleDomainOf(r.Context()); ok {
			access = "console"
		}
		if !cfg.Enabled || !slices.Contains(cfg.ExposeOn, access) {
			http.NotFound(w, r)
			return
		}
		r, ok := api.Authenticate(w, r, svc, local)
		if !ok {
			return
		}
		next.ServeHTTP(w, r)
	})
}
