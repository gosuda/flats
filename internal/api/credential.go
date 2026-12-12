package api

import (
	"net"
	"net/http"
	"net/netip"

	"github.com/gosuda/flats/internal/core"
)

// The credential check of docs/spec/built-in-auth.md on /api, /mcp and /metrics (rules 6, 8, 9, 39, 49 and 66): it
// runs after the guard of the surface, checks the credential that a request sends, and lets a request without one
// through as before. It reads Authorization only, never a cookie.

// credential is what a request that passed the check sent.
type credential int

const (
	noCredential    credential = iota
	localCredential            // the local credential that the host holds
	clientToken                // a client token that exists and has not expired; core.TokenOf names it
)

// The refusals of a valid credential that the path does not take (rules 42, 49 and 54).
var (
	errLocalRemote = kindError{core.ErrForbidden, "the local credential works only on the host: the host takes it only on a loopback request to /api. " +
		"From another machine, send a client token"}
	errLocalOffAPI = kindError{core.ErrForbidden, "the local credential works only on /api of the host; /mcp and /metrics take a client token. " +
		"On the host, run `flats token create NAME --scope agent` (or --scope read)"}
	errReadScope      = kindError{core.ErrForbidden, "This token has the read scope."}
	errTokenOnConsole = kindError{core.ErrForbidden, "A client token never opens the console API."}
)

// tokenFix is the fix of a 401 on /api, /mcp and /metrics (rules 63 and 66).
const tokenFix = "On the host, run `flats token create NAME --scope agent`, then send the token as `Authorization: Bearer`."

// checkCredential checks the credential that r sends (rules 9, 39 and 67). A request without Authorization passes
// unchanged. A credential that is malformed, unknown, expired or revoked gets the one 401 of rule 66 and ok is false;
// the host never serves it as a request without a credential. A valid client token returns r with core.WithToken and
// records its last use (rule 44). The caller decides what the path allows the local credential and each scope.
func checkCredential(w http.ResponseWriter, r *http.Request, svc *core.Service, local string) (_ *http.Request, _ credential, ok bool) {
	value, sent, wellFormed := bearer(r)
	switch {
	case !sent:
		return r, noCredential, true
	case wellFormed && core.SameCredential(value, local):
		return r, localCredential, true
	case wellFormed:
		t, valid, err := svc.AuthenticateToken(r.Context(), value)
		if err != nil {
			fail(w, err)
			return r, noCredential, false
		}
		if valid {
			svc.RecordTokenUse(r.Context(), t, func() string { return ArrivalOf(r, IsHostAddr).Network })
			return r.WithContext(core.WithToken(r.Context(), t)), clientToken, true
		}
	}
	unauthenticated(w, true, tokenFix)
	return r, noCredential, false
}

// Authenticate is the credential check of /mcp and /metrics, which take a client token and refuse the local
// credential with 403 (rule 49). It returns r with the token in its context, or ok false once it has answered.
func Authenticate(w http.ResponseWriter, r *http.Request, svc *core.Service, local string) (*http.Request, bool) {
	r, cred, ok := checkCredential(w, r, svc, local)
	if ok && cred == localCredential {
		writeErr(w, http.StatusForbidden, errLocalOffAPI)
		return r, false
	}
	return r, ok
}

// localCaller reports whether r may call a host-local operation of rule 54 from the loopback: a loopback request that
// no client token authenticated.
func localCaller(r *http.Request) bool {
	_, token := core.TokenOf(r.Context())
	return !token && isLoopback(r)
}

// ArrivalOf names the network r arrived on: external for a declared external origin, tailscale or netbird for a
// console domain, else local for this host itself (loopback or one of its own addresses, as isHost reports) and
// listener with the caller's address for another. Forwarding headers are client-sent and never read.
func ArrivalOf(r *http.Request, isHost func(netip.Addr) bool) core.Arrival {
	ctx := r.Context()
	if origin := ExternalOrigin(ctx); origin != "" {
		return core.Arrival{Network: "external", Origin: origin}
	}
	if prov, _, ok := core.ConsoleDomainOf(ctx); ok {
		switch prov {
		case "tailscale":
			login, node := core.TailnetPeerOf(ctx)
			if login != "" {
				node = ""
			}
			return core.Arrival{Network: "tailscale", Login: login, Node: node}
		case "netbird":
			return core.Arrival{Network: "netbird", Peer: core.NetbirdPeerOf(ctx)}
		}
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		host, _, serr := net.SplitHostPort(r.RemoteAddr)
		if serr != nil {
			host = r.RemoteAddr
		}
		return core.Arrival{Network: "listener", IP: host}
	}
	src := ap.Addr().Unmap()
	if src.IsLoopback() || isHost(src) {
		return core.Arrival{Network: "local"}
	}
	return core.Arrival{Network: "listener", IP: src.String()}
}

// consoleRoute serves fn to a request that passes the console guard. One that carries Authorization gets 403 after
// the guard, whether its credential is valid or not (rule 11). The console names its decider as the requester of the
// approvals it requests (rule 59).
func (s *Server) consoleRoute(w http.ResponseWriter, r *http.Request, fn func(http.ResponseWriter, *http.Request, core.Via)) {
	if err := consoleRequest(r); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if _, sent := r.Header["Authorization"]; sent {
		writeErr(w, http.StatusForbidden, errTokenOnConsole)
		return
	}
	requester := approverOf(r.Context())
	if requester == "" {
		requester = "console"
	}
	// A change of a sealed value that this request makes names who asked in its audit event.
	ctx := core.WithRequester(core.WithAuditActor(r.Context(), consoleActor(r)), requester)
	fn(w, r.WithContext(ctx), core.ViaConsole)
}

// agentRoute serves fn to a request of /api that passed agentRequest, after the credential check. The local
// credential acts as the CLI on the host, only on a loopback request (rules 49, 51 and 52). A read token calls only
// GET and HEAD (rule 42).
func (s *Server) agentRoute(w http.ResponseWriter, r *http.Request, via core.Via, fn func(http.ResponseWriter, *http.Request, core.Via)) {
	r, cred, ok := checkCredential(w, r, s.Svc, s.LocalCredential)
	if !ok {
		return
	}
	switch {
	case cred == localCredential && !LoopbackRequest(r):
		writeErr(w, http.StatusForbidden, errLocalRemote)
		return
	case cred == localCredential:
		ctx := core.WithRequester(core.WithAuditActor(r.Context(), core.HostCLIActor), string(core.ViaCLI))
		r, via = r.WithContext(ctx), core.ViaCLI
	case core.ReadToken(r.Context()) && r.Method != http.MethodGet && r.Method != http.MethodHead:
		writeErr(w, http.StatusForbidden, errReadScope)
		return
	}
	fn(w, r, via)
}
