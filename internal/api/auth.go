package api

import (
	"net"
	"net/http"
	"strings"

	"github.com/gosuda/flats/internal/core"
)

// The host commands of docs/spec/built-in-auth.md: the routes under /api/auth and /api/tokens, which only the `flats`
// command on the host calls, with the local credential (rules 7, 16, 38 and 48 to 52). The other routes check the
// credential that a request sends (credential.go).

// forwardingHeaders are the headers that make a request remote (rule 1).
var forwardingHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Tailscale-User-Login"}

// LoopbackRequest reports whether r is a loopback request (rule 1): a loopback source and destination address, none of
// the forwarding headers, no declared external origin and no console domain. A request without a local address in its
// context is remote. In this release the host commands and agentRoute, for the local credential on /api, use it;
// isLoopback, fromLoopback and requestOnLoopback move to it with the enforcement of the access matrix (rule 79).
func LoopbackRequest(r *http.Request) bool {
	if ExternalOrigin(r.Context()) != "" {
		return false
	}
	if _, _, ok := core.ConsoleDomainOf(r.Context()); ok {
		return false
	}
	for _, h := range forwardingHeaders {
		if _, ok := r.Header[h]; ok {
			return false
		}
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return ok && loopbackAddr(local.String()) && loopbackAddr(r.RemoteAddr)
}

// loopbackAddr reports whether hostport has a loopback IP address, ::ffff:127.0.0.1 included.
func loopbackAddr(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// kindError is an error of one of the core kinds with its own message.
type kindError struct {
	kind error
	msg  string
}

func (e kindError) Error() string { return e.msg }
func (e kindError) Unwrap() error { return e.kind }

// The answers of a host command that the request cannot call (rules 49, 66 and 67).
var (
	errHostOnly = kindError{core.ErrForbidden, "host commands work only on the Flats host: the local credential that they need is valid only on a loopback request. " +
		"Run `flats auth` or `flats token` on the host"}
	errTokenOnHostCommand = kindError{core.ErrForbidden, "a client token never calls a host command: run `flats auth` or `flats token` on the host, where `flats` sends the local credential"}
)

const (
	needLocalCredential = "This host command needs the local credential of the `flats` command on the host."
	badCredential       = "The credential of the request is not valid: it is malformed, unknown, expired or revoked."
	localCredentialFix  = "Run `flats auth` or `flats token` on the host as the user of the host, for example with `sudo -u` or `docker exec`: it reads the local credential from the data directory."
)

// unauthenticated writes 401 with the challenge of rule 66 and fix, the command that gives the credential. sent says
// whether the request sent a credential; the body is the same for every credential that is not valid (rule 67).
func unauthenticated(w http.ResponseWriter, sent bool, fix string) {
	msg, challenge := needLocalCredential, `Bearer realm="flats"`
	if sent {
		msg, challenge = badCredential, `Bearer realm="flats", error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	writeJSON(w, http.StatusUnauthorized, ErrorBody{Error: msg, Category: core.ErrorCategory(core.ErrUnauthenticated),
		Problems: []Problem{{Message: msg, Fix: fix}}})
}

// bearer returns the credential of `Authorization: Bearer <value>`. sent is false without the header; ok is false for a
// header of another form or a value without one of the prefixes of rule 39.
func bearer(r *http.Request) (value string, sent, ok bool) {
	h := r.Header.Values("Authorization")
	if len(h) == 0 {
		return "", false, false
	}
	scheme, value, found := strings.Cut(h[0], " ")
	value = strings.TrimSpace(value)
	ok = len(h) == 1 && found && strings.EqualFold(scheme, "Bearer") && !strings.ContainsAny(value, " \t") &&
		(strings.HasPrefix(value, core.LocalCredentialPrefix) || strings.HasPrefix(value, core.ClientTokenPrefix))
	return value, true, ok
}

// hostCommand serves fn only to a loopback request with the local credential, as the CLI on the host: via cli, with
// the actor `the host CLI` (rules 49 to 52). A remote request gets 403 before any credential check (rule 66).
func (s *Server) hostCommand(fn func(w http.ResponseWriter, r *http.Request, via core.Via)) func(http.ResponseWriter, *http.Request, core.Via) {
	return func(w http.ResponseWriter, r *http.Request, _ core.Via) {
		if !LoopbackRequest(r) {
			writeErr(w, http.StatusForbidden, errHostOnly)
			return
		}
		value, sent, ok := bearer(r)
		switch {
		case !sent:
			unauthenticated(w, false, localCredentialFix)
			return
		case ok && core.SameCredential(value, s.LocalCredential):
			fn(w, r.WithContext(core.WithAuditActor(r.Context(), core.HostCLIActor)), core.ViaCLI)
			return
		case ok:
			_, valid, err := s.Svc.AuthenticateToken(r.Context(), value)
			if err != nil {
				fail(w, err)
				return
			}
			if valid {
				writeErr(w, http.StatusForbidden, errTokenOnHostCommand)
				return
			}
		}
		unauthenticated(w, true, localCredentialFix)
	}
}

// badBody refuses a body that does not decode. No message quotes the body.
func badBody(w http.ResponseWriter, form string) {
	writeErr(w, http.StatusBadRequest, kindError{core.ErrInvalid, "the body must be " + form + "; nothing changed"})
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request, _ core.Via) {
	v, err := s.Svc.AuthStatus(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) setOIDC(w http.ResponseWriter, r *http.Request, via core.Via) {
	var in core.OIDCSetting
	if err := decode(r, &in); err != nil {
		badBody(w, `{"issuer": ..., "client_id": ..., "allow": [...]}`)
		return
	}
	res, err := s.Svc.SetOperatorSignIn(r.Context(), in, via)
	if err != nil {
		fail(w, err)
		return
	}
	writeActionResult(w, res)
}

func (s *Server) changeOIDCAllow(w http.ResponseWriter, r *http.Request, via core.Via) {
	var in core.AllowChange
	if err := decode(r, &in); err != nil {
		badBody(w, `{"add": [...], "remove": [...]}`)
		return
	}
	res, err := s.Svc.ChangeOperatorAllow(r.Context(), in, via)
	if err != nil {
		fail(w, err)
		return
	}
	writeActionResult(w, res)
}

func (s *Server) oidcOff(w http.ResponseWriter, r *http.Request, via core.Via) {
	res, err := s.Svc.OperatorSignInOff(r.Context(), via)
	if err != nil {
		fail(w, err)
		return
	}
	writeActionResult(w, res)
}

func (s *Server) setOIDCSecret(w http.ResponseWriter, r *http.Request, via core.Via) {
	var in struct {
		Value    string `json:"value"`
		Issuer   string `json:"issuer"`
		ClientID string `json:"client_id"`
	}
	if err := decode(r, &in); err != nil {
		// The decoder can quote the body, which holds the value.
		badBody(w, `{"value": ..., "issuer": ..., "client_id": ...} with three strings`)
		return
	}
	res, err := s.Svc.SetConsoleOIDCSecret(r.Context(), in.Value, in.Issuer, in.ClientID, via)
	if err != nil {
		fail(w, err)
		return
	}
	writeActionResult(w, res)
}

func (s *Server) deleteOIDCSecret(w http.ResponseWriter, r *http.Request, via core.Via) {
	res, err := s.Svc.DeleteConsoleOIDCSecret(r.Context(), via)
	if err != nil {
		fail(w, err)
		return
	}
	writeActionResult(w, res)
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, _ core.Via) {
	list, err := s.Svc.ListClientTokens(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": list})
}

// createToken answers 201 with the value, the only answer that holds it (rule 37).
func (s *Server) createToken(w http.ResponseWriter, r *http.Request, via core.Via) {
	var in core.TokenRequest
	if err := decode(r, &in); err != nil {
		badBody(w, `{"name": ..., "scope": "agent" or "read", "expires": ...} with expires optional`)
		return
	}
	t, err := s.Svc.CreateClientToken(r.Context(), in, via)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request, via core.Via) {
	res, err := s.Svc.RevokeClientToken(r.Context(), r.PathValue("name"), via)
	if err != nil {
		fail(w, err)
		return
	}
	writeActionResult(w, res)
}
