package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gosuda/flats/internal/store"
)

// Who made a request, as the records of docs/spec/built-in-auth.md name it: the client token that authenticated it
// (rules 44 and 45), and the requester of an approval it requests (rule 59).

// Token is the client token that authenticated a request.
type Token struct {
	ID    string
	Name  string
	Scope string

	lastUsed time.Time
}

type tokenKey struct{}

// WithToken returns ctx for a request that t authenticated. Its audit actor is `token "<name>"`, and the approval it
// requests, its Autopilot decision and the flat events that name a surface name t (rule 45).
func WithToken(ctx context.Context, t Token) context.Context {
	ctx = WithAuditActor(ctx, fmt.Sprintf("token %q", t.Name))
	return context.WithValue(ctx, tokenKey{}, t)
}

// TokenOf returns the client token that authenticated the request of ctx.
func TokenOf(ctx context.Context) (Token, bool) {
	t, ok := ctx.Value(tokenKey{}).(Token)
	return t, ok
}

// ReadToken reports whether a client token with the read scope authenticated the request of ctx (rule 40): /api
// then serves only GET and HEAD, and /mcp the read server.
func ReadToken(ctx context.Context) bool {
	t, ok := TokenOf(ctx)
	return ok && t.Scope == store.TokenScopeRead
}

type requesterKey struct{}

// WithRequester returns ctx for a request that names by as the requester of the approvals it requests (rule 59): `cli`
// for the local credential, and the decider that the console records for a console request. A request that a token
// authenticated names the token instead.
func WithRequester(ctx context.Context, by string) context.Context {
	return context.WithValue(ctx, requesterKey{}, by)
}

// requester returns requested_token_id and requested_by of an approval that the request of ctx requests: the token
// that authenticated it, else the requester of WithRequester, else none.
func requester(ctx context.Context) (tokenID, by string) {
	if t, ok := TokenOf(ctx); ok {
		return t.ID, "token:" + t.Name
	}
	by, _ = ctx.Value(requesterKey{}).(string)
	return "", by
}

// surface names the surface via in a flat event, with the client token that authenticated the request (rule 45).
func surface(ctx context.Context, via Via) string {
	if t, ok := TokenOf(ctx); ok {
		return fmt.Sprintf("%s with token %q", via, t.Name)
	}
	return string(via)
}

// AuthenticateToken returns the client token whose value is value when it exists and has not expired (rule 39). It
// looks the token up by the SHA-256 hash of the whole value on every call, so a revocation applies to the next request
// (rule 46), and it never says which check failed (rule 67).
func (s *Service) AuthenticateToken(ctx context.Context, value string) (Token, bool, error) {
	if !strings.HasPrefix(value, ClientTokenPrefix) {
		return Token{}, false, nil
	}
	t, err := s.st.ClientTokenByHash(ctx, tokenHash(value))
	if errors.Is(err, store.ErrNotFound) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	if !t.ExpiresAt.IsZero() && !s.now().Before(t.ExpiresAt) {
		return Token{}, false, nil
	}
	return Token{ID: t.ID, Name: t.Name, Scope: t.Scope, lastUsed: t.LastUsedAt}, true, nil
}

// tokenUseInterval is the shortest time between two writes of a token's last use (rule 44).
const tokenUseInterval = time.Minute

// RecordTokenUse records that t was used now, from the network that arrival names, at most once a minute per token
// (rule 44). It calls arrival only when it writes. A failed write is logged and does not refuse the request.
func (s *Service) RecordTokenUse(ctx context.Context, t Token, arrival func() string) {
	now := s.now()
	if now.Sub(t.lastUsed) < tokenUseInterval {
		return
	}
	if err := s.st.TouchClientToken(ctx, t.ID, arrival(), now, tokenUseInterval); err != nil {
		s.logf("record the use of token %q: %v", t.Name, err)
	}
}
