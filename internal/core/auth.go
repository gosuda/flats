package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gosuda/flats/internal/store"
)

// The sign-in setting of the console and the client tokens of docs/spec/built-in-auth.md. This release stores them
// and answers the host commands; no request checks a session or a token yet (delivery steps 2 to 4 of the spec).

// NotUsedYet says what the stored setting and tokens do in this release, so that no answer claims a protection that
// the host does not give.
const NotUsedYet = "This release stores console sign-in and client tokens and does not check them yet: every request works as before."

const (
	maxOperatorEntry = 256
	maxTokenLife     = 2 // years (rule 36)
)

// OIDCSetting is the body of PUT /api/auth/oidc (rule 16).
type OIDCSetting struct {
	Issuer   string   `json:"issuer"`
	ClientID string   `json:"client_id"`
	Allow    []string `json:"allow"`
}

// AllowChange is the body of PATCH /api/auth/oidc.
type AllowChange struct {
	Add    []string `json:"add"`
	Remove []string `json:"remove"`
}

// AuthView is the answer of GET /api/auth.
type AuthView struct {
	OIDC     *OIDCView `json:"oidc"` // null while sign-in is off
	Loopback string    `json:"loopback"`
	Sessions int       `json:"sessions"`
	Tokens   int       `json:"tokens"`
}

// OIDCView is the stored sign-in setting.
type OIDCView struct {
	Issuer   string   `json:"issuer"`
	ClientID string   `json:"client_id"`
	Allow    []string `json:"allow"`
	Seq      int64    `json:"seq"`
	// ClientSecret is null without a binding. Stored is false for a binding whose value `flats secret reset` removed:
	// sign-in then counts it as no secret (rule 15).
	ClientSecret *ClientSecretView `json:"client_secret"`
	// LastCheck is null until the host checked the discovery document of the issuer (rule 18).
	LastCheck *CheckView `json:"last_check"`
}

// ClientSecretView is the binding of the client secret, never its value.
type ClientSecretView struct {
	Issuer    string     `json:"issuer"`
	ClientID  string     `json:"client_id"`
	Stored    bool       `json:"stored"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// CheckView is the last check of the discovery document.
type CheckView struct {
	At    time.Time `json:"at"`
	Error string    `json:"error,omitempty"`
}

// TokenRequest is the body of POST /api/tokens (rule 38). Expires is an RFC 3339 time, a Go duration such as 720h, or
// a number of days such as 90d; empty is no expiry.
type TokenRequest struct {
	Name    string `json:"name"`
	Scope   string `json:"scope"`
	Expires string `json:"expires,omitempty"`
}

// TokenView is a client token without its value.
type TokenView struct {
	Name         string     `json:"name"`
	Scope        string     `json:"scope"`
	CreatedAt    time.Time  `json:"created_at"`
	CreatedBy    string     `json:"created_by"`
	ExpiresAt    *time.Time `json:"expires_at"`
	Expired      bool       `json:"expired"`
	LastUsedAt   *time.Time `json:"last_used_at"`
	LastUsedFrom string     `json:"last_used_from,omitempty"`
}

// CreatedToken is the answer of a creation, the only answer that holds the value (rule 37).
type CreatedToken struct {
	TokenView
	Value string `json:"value"`
}

// hostCommand refuses a host command that does not come from the CLI on the host (rules 16 and 38). The routes give
// via cli only to a request with the local credential.
func hostCommand(via Via, command string) error {
	if via != ViaCLI {
		return forbiddenf("this is a host command: run `%s` on the Flats host", command)
	}
	return nil
}

// operatorEntry checks one allowlist entry by rule 14 and returns the form that the host stores. An email is lower
// case; a subject is kept byte for byte. An email has at most 256 bytes, as a subject does: no real address is longer.
func operatorEntry(e string) (string, error) {
	visible := !strings.ContainsFunc(e, func(r rune) bool { return !visibleASCII(r) })
	if subject, ok := strings.CutPrefix(e, "sub:"); ok {
		switch {
		case subject == "":
			return "", invalidf("the allowlist entry sub: has no subject (rule 14)")
		case len(subject) > maxOperatorEntry:
			return "", invalidf("an allowlist entry has a subject of more than %d bytes (rule 14)", maxOperatorEntry)
		case !visible:
			return "", invalidf("the allowlist entry %q has a character that is not visible ASCII (rule 14)", e)
		}
		return e, nil
	}
	switch {
	case len(e) > maxOperatorEntry:
		return "", invalidf("an allowlist entry has more than %d bytes (rule 14)", maxOperatorEntry)
	case !visible:
		return "", invalidf("the allowlist entry %q has a character that is not visible ASCII (rule 14)", e)
	case strings.HasPrefix(e, "@"):
		return "", invalidf("the allowlist entry %q is a domain, and domain entries are not supported: list each email address or sub:<subject> (rule 14)", e)
	case strings.Count(e, "@") != 1 || strings.HasSuffix(e, "@"):
		return "", invalidf("the allowlist entry %q is neither an email address nor sub:<subject> (rule 14)", e)
	}
	return strings.ToLower(e), nil
}

// operatorEntries normalizes entries, without duplicates and in byte order.
func operatorEntries(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		n, err := operatorEntry(e)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// checkAllowCount refuses an empty list and one of more than 100 entries (rule 14).
func checkAllowCount(list []string) error {
	switch {
	case len(list) == 0:
		return invalidf("the allowlist needs at least one entry: with none, no one could sign in (rule 14); turn sign-in off with `flats auth oidc off` instead")
	case len(list) > maxSignInEntries:
		return invalidf("the allowlist would have %d entries, and it has at most %d (rule 14)", len(list), maxSignInEntries)
	}
	return nil
}

// SetOperatorSignIn replaces the sign-in setting of the console (rules 13, 14 and 16). A setting equal to the stored
// one changes nothing and says unchanged.
func (s *Service) SetOperatorSignIn(ctx context.Context, in OIDCSetting, via Via) (ActionResult, error) {
	if err := hostCommand(via, "flats auth oidc set"); err != nil {
		return ActionResult{}, err
	}
	iss, err := signInIssuer(in.Issuer)
	if err != nil {
		return ActionResult{}, err
	}
	cid, err := signInClientID(in.ClientID)
	if err != nil {
		return ActionResult{}, err
	}
	allow, err := operatorEntries(in.Allow)
	if err == nil {
		err = checkAllowCount(allow)
	}
	if err != nil {
		return ActionResult{}, err
	}
	ed, err := s.st.EditOperatorSignIn(ctx, func(*store.OperatorSignIn) (*store.OperatorSignIn, error) {
		return &store.OperatorSignIn{Issuer: iss, ClientID: cid, Allow: allow}, nil
	}, s.audit(ctx, via))
	if err != nil {
		return ActionResult{}, err
	}
	if !ed.Changed {
		return doneResult(fmt.Sprintf("console sign-in unchanged (sequence %d)", ed.To.Seq)), nil
	}
	msg := fmt.Sprintf("console sign-in set: issuer %s, client ID %s, %d allowlist entries (sequence %d)", iss, cid, len(allow), ed.To.Seq)
	return doneResult(msg + secretNote(ed.To) + ". " + NotUsedYet), nil
}

// ChangeOperatorAllow adds and removes allowlist entries of the stored setting (rule 16). Adding an entry that the
// list has changes nothing; removing one that it does not have, and an entry both added and removed, are refused.
func (s *Service) ChangeOperatorAllow(ctx context.Context, ch AllowChange, via Via) (ActionResult, error) {
	if err := hostCommand(via, "flats auth oidc allow"); err != nil {
		return ActionResult{}, err
	}
	add, err := operatorEntries(ch.Add)
	if err != nil {
		return ActionResult{}, err
	}
	remove, err := operatorEntries(ch.Remove)
	if err != nil {
		return ActionResult{}, err
	}
	switch both := slices.IndexFunc(add, func(e string) bool { return slices.Contains(remove, e) }); {
	case len(add)+len(remove) == 0:
		return ActionResult{}, invalidf("name at least one allowlist entry to add or remove")
	case both >= 0:
		return ActionResult{}, invalidf("the allowlist entry %q is both added and removed", add[both])
	}
	ed, err := s.st.EditOperatorSignIn(ctx, func(cur *store.OperatorSignIn) (*store.OperatorSignIn, error) {
		if cur == nil {
			return nil, withKind(ErrConflict, errors.New("console sign-in is off: set it up with `flats auth oidc set` first"))
		}
		for _, e := range remove {
			if !slices.Contains(cur.Allow, e) {
				return nil, invalidf("%q is not on the allowlist; nothing changed", e)
			}
		}
		list := slices.DeleteFunc(slices.Concat(cur.Allow, add), func(e string) bool { return slices.Contains(remove, e) })
		slices.Sort(list)
		list = slices.Compact(list)
		if err := checkAllowCount(list); err != nil {
			return nil, err
		}
		return &store.OperatorSignIn{Issuer: cur.Issuer, ClientID: cur.ClientID, Allow: list}, nil
	}, s.audit(ctx, via))
	if err != nil {
		return ActionResult{}, err
	}
	if !ed.Changed {
		return doneResult(fmt.Sprintf("console sign-in allowlist unchanged: it has every entry (sequence %d)", ed.To.Seq)), nil
	}
	return doneResult(fmt.Sprintf("console sign-in allowlist changed: %d entries (sequence %d)", len(ed.To.Allow), ed.To.Seq)), nil
}

// OperatorSignInOff removes the sign-in setting and its client secret (rule 16). The loopback mode stays (rule 12).
func (s *Service) OperatorSignInOff(ctx context.Context, via Via) (ActionResult, error) {
	if err := hostCommand(via, "flats auth oidc off"); err != nil {
		return ActionResult{}, err
	}
	ed, err := s.st.EditOperatorSignIn(ctx, func(*store.OperatorSignIn) (*store.OperatorSignIn, error) { return nil, nil }, s.audit(ctx, via))
	if err != nil {
		return ActionResult{}, err
	}
	if !ed.Changed {
		return doneResult("console sign-in is already off"), nil
	}
	msg := "console sign-in is off"
	if ed.From.Secret != (store.SignInBinding{}) {
		msg += ", and its client secret is removed"
	}
	return doneResult(msg), nil
}

// secretNote says when the client secret is bound to another issuer or client ID than the setting (rule 15).
func secretNote(in *store.OperatorSignIn) string {
	b := in.Secret
	if b == (store.SignInBinding{}) || (b.Issuer == in.Issuer && b.ClientID == in.ClientID) {
		return ""
	}
	return fmt.Sprintf("; the client secret is bound to issuer %s and client ID %s, so sign-in will not send it: set it again with `flats auth oidc secret set`", b.Issuer, b.ClientID)
}

// SetConsoleOIDCSecret stores the client secret of console sign-in as the operator key console-oidc, bound to issuer
// and clientID (rule 15). Sign-in must be set up: the binding is stored with the setting. No message holds the value.
func (s *Service) SetConsoleOIDCSecret(ctx context.Context, value, issuer, clientID string, via Via) (ActionResult, error) {
	if err := hostCommand(via, "flats auth oidc secret set"); err != nil {
		return ActionResult{}, err
	}
	iss, err := signInIssuer(issuer)
	if err != nil {
		return ActionResult{}, err
	}
	cid, err := signInClientID(clientID)
	if err != nil {
		return ActionResult{}, err
	}
	if err := checkSignInSecret(value); err != nil {
		return ActionResult{}, err
	}
	g, err := s.aead()
	if err != nil {
		return ActionResult{}, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return ActionResult{}, err
	}
	k := store.HostKey{ID: HostKeyConsoleOIDC, Nonce: nonce, Ciphertext: g.Seal(nil, nonce, []byte(value), hostKeyAAD(HostKeyConsoleOIDC)),
		KeyID: s.secretKeyID, Source: KeySourceCLI, UpdatedAt: s.now()}
	b := store.SignInBinding{Issuer: iss, ClientID: cid}
	if err := s.st.PutConsoleOIDCSecret(ctx, k, b, s.audit(ctx, via)); err != nil {
		if errors.Is(err, store.ErrNoOperatorSignIn) {
			return ActionResult{}, withKind(ErrConflict, errors.New("console sign-in is off, and the client secret is stored with its setting: set it up with `flats auth oidc set` first; nothing changed"))
		}
		return ActionResult{}, err
	}
	msg := fmt.Sprintf("the console sign-in client secret is stored for issuer %s and client ID %s", iss, cid)
	if st, err := s.st.GetAuth(ctx); err == nil && st.SignIn != nil {
		msg += secretNote(st.SignIn)
	}
	return doneResult(msg), nil
}

// DeleteConsoleOIDCSecret removes the client secret of console sign-in and its binding (rule 16). Without either it
// answers not found.
func (s *Service) DeleteConsoleOIDCSecret(ctx context.Context, via Via) (ActionResult, error) {
	if err := hostCommand(via, "flats auth oidc secret rm"); err != nil {
		return ActionResult{}, err
	}
	if err := s.st.DeleteConsoleOIDCSecret(ctx, s.audit(ctx, via)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ActionResult{}, fmt.Errorf("console sign-in has no client secret: %w", store.ErrNotFound)
		}
		return ActionResult{}, err
	}
	return doneResult("the console sign-in client secret is removed; sign-in uses a public client with PKCE"), nil
}

// AuthStatus is the stored state of authentication (rules 16 and 18 and the route GET /api/auth).
func (s *Service) AuthStatus(ctx context.Context) (AuthView, error) {
	st, err := s.st.GetAuth(ctx)
	if err != nil {
		return AuthView{}, err
	}
	v := AuthView{Loopback: st.Loopback, Sessions: st.Sessions, Tokens: st.Tokens}
	if in := st.SignIn; in != nil {
		v.OIDC = &OIDCView{Issuer: in.Issuer, ClientID: in.ClientID, Allow: in.Allow, Seq: in.Seq}
		if in.Secret != (store.SignInBinding{}) {
			v.OIDC.ClientSecret = &ClientSecretView{Issuer: in.Secret.Issuer, ClientID: in.Secret.ClientID, Stored: st.SecretStored}
			if st.SecretStored {
				at := st.SecretUpdatedAt
				v.OIDC.ClientSecret.UpdatedAt = &at
			}
		}
		if !in.CheckedAt.IsZero() {
			v.OIDC.LastCheck = &CheckView{At: in.CheckedAt, Error: in.CheckError}
		}
	}
	return v, nil
}

// tokenName is the form of a token name (rule 35).
var tokenName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// tokenExpiry parses the expiry of a new token at now (rule 36): the zero time for none.
func tokenExpiry(raw string, now time.Time) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		d, derr := time.ParseDuration(raw)
		if days, ok := strings.CutSuffix(raw, "d"); ok {
			// Bounded before the multiplication, which would wrap: the check below refuses more than 2 years anyway.
			n, nerr := strconv.Atoi(days)
			d, derr = time.Duration(min(max(n, -1), 1000))*24*time.Hour, nerr
		}
		if derr != nil {
			return time.Time{}, invalidf("member expires must be an RFC 3339 time, a duration such as 720h or a number of days such as 90d (rule 36)")
		}
		at = now.Add(d)
	}
	if at.Before(now.Add(time.Hour)) || at.After(now.AddDate(maxTokenLife, 0, 0)) {
		return time.Time{}, invalidf("member expires must be from 1 hour to 2 years away (rule 36)")
	}
	return at.UTC(), nil
}

// tokenHash is the stored form of a client token: the SHA-256 hash of its whole value (rules 34 and 39).
func tokenHash(value string) []byte {
	h := sha256.Sum256([]byte(value))
	return h[:]
}

func tokenView(t store.ClientToken, now time.Time) TokenView {
	v := TokenView{Name: t.Name, Scope: t.Scope, CreatedAt: t.CreatedAt, CreatedBy: t.CreatedBy, LastUsedFrom: t.LastUsedFrom}
	if !t.ExpiresAt.IsZero() {
		at := t.ExpiresAt
		v.ExpiresAt, v.Expired = &at, !now.Before(at)
	}
	if !t.LastUsedAt.IsZero() {
		at := t.LastUsedAt
		v.LastUsedAt = &at
	}
	return v
}

// CreateClientToken makes a client token and answers its value once (rules 34 to 37). Only the CLI on the host makes
// one in this release; the creator is recorded as `cli` (rule 59).
func (s *Service) CreateClientToken(ctx context.Context, req TokenRequest, via Via) (CreatedToken, error) {
	if err := hostCommand(via, "flats token create"); err != nil {
		return CreatedToken{}, err
	}
	if !tokenName.MatchString(req.Name) {
		return CreatedToken{}, invalidf("a token name has 1 to 64 characters from a to z, 0 to 9, '.', '_' and '-', and starts with a letter or a digit (rule 35)")
	}
	if req.Scope != store.TokenScopeAgent && req.Scope != store.TokenScopeRead {
		return CreatedToken{}, invalidf("member scope must be agent or read (rule 34)")
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	expires, err := tokenExpiry(req.Expires, now)
	if err != nil {
		return CreatedToken{}, err
	}
	value, err := newCredential(ClientTokenPrefix)
	if err != nil {
		return CreatedToken{}, err
	}
	t, err := s.st.CreateClientToken(ctx, store.ClientToken{Name: req.Name, Scope: req.Scope, CreatedAt: now, CreatedBy: string(ViaCLI), ExpiresAt: expires}, tokenHash(value), s.audit(ctx, via))
	switch {
	case errors.Is(err, store.ErrExists):
		return CreatedToken{}, withKind(ErrConflict, fmt.Errorf("a token named %s exists: revoke it with `flats token revoke %s` or choose another name", req.Name, req.Name))
	case errors.Is(err, store.ErrTokenLimit):
		return CreatedToken{}, withKind(ErrConflict, fmt.Errorf("the host keeps at most %d tokens, expired ones included: revoke one with `flats token revoke NAME` first", store.MaxClientTokens))
	case err != nil:
		return CreatedToken{}, err
	}
	return CreatedToken{TokenView: tokenView(t, now), Value: value}, nil
}

// ListClientTokens lists the client tokens without their values, expired ones included (rule 36).
func (s *Service) ListClientTokens(ctx context.Context) ([]TokenView, error) {
	list, err := s.st.ListClientTokens(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]TokenView, 0, len(list))
	for _, t := range list {
		out = append(out, tokenView(t, now))
	}
	return out, nil
}

// RevokeClientToken removes a client token at once (rule 46).
func (s *Service) RevokeClientToken(ctx context.Context, name string, via Via) (ActionResult, error) {
	if _, err := s.st.RevokeClientToken(ctx, name, s.audit(ctx, via)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ActionResult{}, fmt.Errorf("no token is named %q: %w", name, store.ErrNotFound)
		}
		return ActionResult{}, err
	}
	return doneResult(fmt.Sprintf("token %s revoked", name)), nil
}

// ValidClientToken reports whether value is a client token that exists and has not expired. It never says which of
// those failed (rule 67).
func (s *Service) ValidClientToken(ctx context.Context, value string) (bool, error) {
	if !strings.HasPrefix(value, ClientTokenPrefix) {
		return false, nil
	}
	t, err := s.st.ClientTokenByHash(ctx, tokenHash(value))
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return t.ExpiresAt.IsZero() || s.now().Before(t.ExpiresAt), nil
}

func doneResult(msg string) ActionResult { return ActionResult{Status: "done", Message: msg} }
