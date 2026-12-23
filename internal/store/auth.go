package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The storage of docs/spec/built-in-auth.md: the sign-in setting of the console, the loopback mode, operator sessions
// and client tokens (rule 77). The client secret of console sign-in is the operator key ConsoleOIDCKeyID, and its
// binding is two columns of the sign-in setting.

// ConsoleOIDCKeyID is the ID of the operator key that holds the client secret of console sign-in (rule 15).
const ConsoleOIDCKeyID = "console-oidc"

// Kinds of the audit events of built-in authentication that schema 31 stores (rule 73).
const (
	AuditAuthOIDCSet = "auth.oidc.set"
	AuditAuthOIDCOff = "auth.oidc.off"
	AuditTokenCreate = "token.create"
	AuditTokenRevoke = "token.revoke"
)

// Scopes of a client token (rule 34).
const (
	TokenScopeAgent = "agent"
	TokenScopeRead  = "read"
)

// MaxClientTokens is the number of client tokens that the host keeps at most (rule 35).
const MaxClientTokens = 100

// ErrNoOperatorSignIn refuses a client secret while sign-in is off: its binding is stored with the setting, and the
// host stores no setting while sign-in is off (rules 15 and 77).
var ErrNoOperatorSignIn = errors.New("console sign-in is off")

// ErrTokenLimit refuses a new client token while MaxClientTokens exist (rule 35).
var ErrTokenLimit = errors.New("the host keeps at most 100 client tokens")

// addOperatorAccess is the migration to schema 31 (rule 77). host_keys has a CHECK on its IDs, so console-oidc needs a
// new table, as schema 26 did for the webhook keys; the rows are kept as they are.
func addOperatorAccess(ctx context.Context, x executor) error {
	if _, err := x.ExecContext(ctx, `
CREATE TABLE host_keys_v31 (
  id TEXT PRIMARY KEY CHECK (id IN ('tailscale', 'zrok', 'netbird', 'webhook-url', 'webhook-secret', 'console-oidc')),
  nonce BLOB,
  ciphertext BLOB,
  source TEXT NOT NULL CHECK (source IN ('console', 'cli', 'flag', 'env', 'config')),
  updated_at INTEGER NOT NULL,
  last_error TEXT NOT NULL DEFAULT '',
  key_id TEXT NOT NULL DEFAULT '',
  CHECK ((nonce IS NULL) = (ciphertext IS NULL))
);
INSERT INTO host_keys_v31 (id, nonce, ciphertext, source, updated_at, last_error, key_id)
  SELECT id, nonce, ciphertext, source, updated_at, last_error, key_id FROM host_keys;
DROP TABLE host_keys;
ALTER TABLE host_keys_v31 RENAME TO host_keys;
CREATE TABLE IF NOT EXISTS operator_signin (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  issuer TEXT NOT NULL,
  client_id TEXT NOT NULL,
  allow TEXT NOT NULL,
  seq INTEGER NOT NULL CHECK (seq >= 1),
  secret_issuer TEXT NOT NULL DEFAULT '',
  secret_client_id TEXT NOT NULL DEFAULT '',
  checked_at INTEGER NOT NULL DEFAULT 0,
  check_error TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS loopback_mode (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  mode TEXT NOT NULL CHECK (mode IN ('open', 'strict')),
  updated_at INTEGER NOT NULL
);
INSERT OR IGNORE INTO loopback_mode (id, mode, updated_at) VALUES (1, 'open', 0);
CREATE TABLE IF NOT EXISTS operator_sessions (
  hash BLOB PRIMARY KEY CHECK (length(hash) = 32),
  via TEXT NOT NULL CHECK (via IN ('oidc', 'link')),
  principal TEXT NOT NULL,
  sub TEXT NOT NULL DEFAULT '',
  email TEXT NOT NULL DEFAULT '',
  issuer TEXT NOT NULL DEFAULT '',
  client_id TEXT NOT NULL DEFAULT '',
  address TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS operator_sessions_expires_at ON operator_sessions(expires_at);
CREATE INDEX IF NOT EXISTS operator_sessions_created_at ON operator_sessions(created_at);
CREATE TABLE IF NOT EXISTS client_tokens (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  scope TEXT NOT NULL CHECK (scope IN ('agent', 'read')),
  hash BLOB NOT NULL UNIQUE CHECK (length(hash) = 32),
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL,
  expires_at INTEGER,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  last_used_from TEXT NOT NULL DEFAULT '' CHECK (last_used_from IN ('', 'local', 'tailscale', 'netbird', 'external', 'listener'))
);`); err != nil {
		return err
	}
	if err := addColumn(ctx, x, "approvals", "requested_token_id", "TEXT"); err != nil {
		return err
	}
	return addColumn(ctx, x, "approvals", "requested_by", "TEXT NOT NULL DEFAULT ''")
}

// OperatorSignIn is the sign-in setting of the console (rules 12 to 15), normalized by the service, with Allow in
// byte order and without duplicates.
type OperatorSignIn struct {
	Issuer   string
	ClientID string
	Allow    []string
	Seq      int64
	// Secret is the issuer and the client ID that the client secret is bound to, both empty without a binding.
	Secret     SignInBinding
	CheckedAt  time.Time // zero: not yet checked (rule 18)
	CheckError string
	UpdatedAt  time.Time
}

// sameSetting reports whether two settings have the same issuer, client ID and allowlist; nil is sign-in off.
func sameSetting(a, b *OperatorSignIn) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Issuer == b.Issuer && a.ClientID == b.ClientID && slices.Equal(a.Allow, b.Allow)
}

// AuthState is what `GET /api/auth` reads, in one transaction.
type AuthState struct {
	SignIn *OperatorSignIn // nil while sign-in is off
	// SecretStored reports whether console-oidc holds a value, and SecretUpdatedAt when it was set.
	SecretStored    bool
	SecretUpdatedAt time.Time
	Loopback        string
	Sessions        int
	Tokens          int
}

func readOperatorSignIn(ctx context.Context, x executor) (*OperatorSignIn, error) {
	var in OperatorSignIn
	var allow string
	var checked, updated int64
	err := x.QueryRowContext(ctx, `SELECT issuer,client_id,allow,seq,secret_issuer,secret_client_id,checked_at,check_error,updated_at FROM operator_signin WHERE id=1`).
		Scan(&in.Issuer, &in.ClientID, &allow, &in.Seq, &in.Secret.Issuer, &in.Secret.ClientID, &checked, &in.CheckError, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(allow), &in.Allow); err != nil || len(in.Allow) == 0 {
		return nil, errors.New("the stored allowlist of console sign-in cannot be read")
	}
	if checked != 0 {
		in.CheckedAt = fromUnix(checked)
	}
	in.UpdatedAt = fromUnix(updated)
	return &in, nil
}

// GetAuth reads the sign-in setting, the state of its client secret, the loopback mode and the numbers of sessions and
// tokens in one transaction.
func (s *Store) GetAuth(ctx context.Context) (AuthState, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AuthState{}, err
	}
	defer tx.Rollback()
	var st AuthState
	if st.SignIn, err = readOperatorSignIn(ctx, tx); err != nil {
		return AuthState{}, err
	}
	k, err := getHostKey(ctx, tx, ConsoleOIDCKeyID)
	switch {
	case err == nil:
		st.SecretStored, st.SecretUpdatedAt = k.HasValue(), k.UpdatedAt
	case !errors.Is(err, ErrNotFound):
		return AuthState{}, err
	}
	err = tx.QueryRowContext(ctx, `SELECT mode, (SELECT COUNT(*) FROM operator_sessions), (SELECT COUNT(*) FROM client_tokens) FROM loopback_mode WHERE id=1`).
		Scan(&st.Loopback, &st.Sessions, &st.Tokens)
	return st, err
}

// SignInEdit is what EditOperatorSignIn did: the setting before and after, nil for off, and whether it changed.
type SignInEdit struct {
	From, To *OperatorSignIn
	Changed  bool
}

// EditOperatorSignIn changes the sign-in setting in one write transaction. edit gets the stored setting (nil while
// sign-in is off) and returns the new issuer, client ID and allowlist, or nil for off; the store keeps the binding of
// the client secret, and the last check while the issuer and the client ID stay. A result with the stored issuer,
// client ID and allowlist writes nothing. Otherwise the sequence rises by 1 (a new setting after off starts at 1) and
// the change writes auth.oidc.set or auth.oidc.off (rule 17). Off also removes the client secret with a key.delete
// event, so that no stored value is left without a binding (rule 15). An error of edit changes nothing.
func (s *Store) EditOperatorSignIn(ctx context.Context, edit func(cur *OperatorSignIn) (*OperatorSignIn, error), a Audit) (SignInEdit, error) {
	var ed SignInEdit
	_, err := s.immediate(ctx, func(x executor) (bool, error) {
		cur, err := readOperatorSignIn(ctx, x)
		if err != nil {
			return false, err
		}
		next, err := edit(cur)
		if err != nil {
			return false, err
		}
		ed = SignInEdit{From: cur, To: cur}
		if sameSetting(cur, next) {
			return false, nil
		}
		ed.Changed = true
		if next == nil {
			ed.To = nil
			return true, signInOff(ctx, x, cur, a)
		}
		n := *next
		n.Seq, n.UpdatedAt = 1, a.Time
		if n.UpdatedAt.IsZero() {
			n.UpdatedAt = time.Now()
		}
		if cur != nil {
			n.Seq, n.Secret, n.CheckedAt, n.CheckError = cur.Seq+1, cur.Secret, cur.CheckedAt, cur.CheckError
			if n.Issuer != cur.Issuer || n.ClientID != cur.ClientID {
				// The last check (rule 18) is of the issuer and client ID that it fetched.
				n.CheckedAt, n.CheckError = time.Time{}, ""
			}
		}
		list, err := json.Marshal(n.Allow)
		if err != nil {
			return false, err
		}
		checked := int64(0)
		if !n.CheckedAt.IsZero() {
			checked = unix(n.CheckedAt)
		}
		if _, err := x.ExecContext(ctx, `INSERT INTO operator_signin (id,issuer,client_id,allow,seq,secret_issuer,secret_client_id,checked_at,check_error,updated_at) VALUES (1,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET issuer=excluded.issuer, client_id=excluded.client_id, allow=excluded.allow, seq=excluded.seq, checked_at=excluded.checked_at, check_error=excluded.check_error, updated_at=excluded.updated_at`,
			n.Issuer, n.ClientID, string(list), n.Seq, n.Secret.Issuer, n.Secret.ClientID, checked, n.CheckError, unix(n.UpdatedAt)); err != nil {
			return false, err
		}
		e := a.event(AuditAuthOIDCSet)
		e.Data = authOIDCSetData(cur, &n)
		ed.To = &n
		return true, appendAudit(ctx, x, e)
	})
	if err != nil {
		return SignInEdit{}, err
	}
	return ed, nil
}

// signInOff removes the setting and the client secret, and writes auth.oidc.off with the sequence that the change
// would have given.
func signInOff(ctx context.Context, x executor, cur *OperatorSignIn, a Audit) error {
	if _, err := x.ExecContext(ctx, `DELETE FROM operator_signin WHERE id=1`); err != nil {
		return err
	}
	if err := deleteConsoleOIDC(ctx, x, cur.Secret, a); err != nil {
		return err
	}
	e := a.event(AuditAuthOIDCOff)
	e.Data = AuditData(map[string]any{"seq": cur.Seq + 1})
	return appendAudit(ctx, x, e)
}

// authOIDCSetRow is the data of an auth.oidc.set event (rule 73).
type authOIDCSetRow struct {
	Issuer    string   `json:"issuer"`
	ClientID  string   `json:"client_id"`
	Count     int      `json:"count"`
	Added     []string `json:"added"`
	Removed   []string `json:"removed"`
	Seq       int64    `json:"seq"`
	Truncated bool     `json:"truncated,omitempty"`
}

// authOIDCSetData is the data of an auth.oidc.set event. An issuer and a client ID fit into a row together, and the
// entries that do not fit are cut as signInSetData cuts them, with truncated.
func authOIDCSetData(from, to *OperatorSignIn) json.RawMessage {
	var old []string
	if from != nil {
		old = from.Allow
	}
	row := authOIDCSetRow{Issuer: to.Issuer, ClientID: to.ClientID, Count: len(to.Allow), Seq: to.Seq}
	row.Added, row.Removed = diffSorted(to.Allow, old), diffSorted(old, to.Allow)
	if b := auditJSON(row); len(b) <= MaxAuditData {
		return b
	}
	added, removed := row.Added, row.Removed
	row.Added, row.Removed, row.Truncated = []string{}, []string{}, true
	room := MaxAuditData - len(auditJSON(row))
	row.Added, room = fitEntries(added, room)
	if len(row.Added) == len(added) {
		row.Removed, _ = fitEntries(removed, room)
	}
	return auditJSON(row)
}

// consoleOIDCData is the data of a key.set or key.delete event of the client secret: its binding (rule 73).
func consoleOIDCData(fields map[string]any, b SignInBinding) json.RawMessage {
	fields["issuer"], fields["client_id"] = b.Issuer, b.ClientID
	return auditJSON(fields)
}

// deleteConsoleOIDC removes the client secret, and writes key.delete with binding b when it held a value.
func deleteConsoleOIDC(ctx context.Context, x executor, b SignInBinding, a Audit) error {
	old, err := getHostKey(ctx, x, ConsoleOIDCKeyID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := x.ExecContext(ctx, `DELETE FROM host_keys WHERE id=?`, ConsoleOIDCKeyID); err != nil {
		return err
	}
	if !old.HasValue() {
		return nil
	}
	e := a.event(AuditKeyDelete)
	e.Name = ConsoleOIDCKeyID
	e.Data = consoleOIDCData(map[string]any{"reason": "removed"}, b)
	return appendAudit(ctx, x, e)
}

// PutConsoleOIDCSecret stores k as the client secret of console sign-in, bound to b, and writes its key.set event in
// one write transaction (rule 15). While sign-in is off it changes nothing and returns ErrNoOperatorSignIn. The binding
// does not change the sequence: it is not part of the setting (rule 17).
func (s *Store) PutConsoleOIDCSecret(ctx context.Context, k HostKey, b SignInBinding, a Audit) error {
	_, err := s.immediate(ctx, func(x executor) (bool, error) {
		res, err := x.ExecContext(ctx, `UPDATE operator_signin SET secret_issuer=?, secret_client_id=? WHERE id=1`, b.Issuer, b.ClientID)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return false, ErrNoOperatorSignIn
		}
		// getHostKey gives the zero record, which holds no value, for a key that is not stored.
		old, err := getHostKey(ctx, x, k.ID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return false, err
		}
		if _, err := x.ExecContext(ctx, `INSERT INTO host_keys (id, nonce, ciphertext, source, updated_at, last_error, key_id) VALUES (?,?,?,?,?,'',?)
ON CONFLICT(id) DO UPDATE SET nonce=excluded.nonce, ciphertext=excluded.ciphertext, source=excluded.source,
  updated_at=excluded.updated_at, last_error='', key_id=excluded.key_id`,
			k.ID, k.Nonce, k.Ciphertext, k.Source, unix(k.UpdatedAt), k.KeyID); err != nil {
			return false, err
		}
		e := a.event(AuditKeySet)
		e.Name = k.ID
		e.Data = consoleOIDCData(map[string]any{"replaced": old.HasValue()}, b)
		return true, appendAudit(ctx, x, e)
	})
	return err
}

// DeleteConsoleOIDCSecret removes the client secret of console sign-in and its binding in one write transaction, with
// a key.delete event when a value was stored. With neither a value nor a binding it changes nothing and returns
// ErrNotFound.
func (s *Store) DeleteConsoleOIDCSecret(ctx context.Context, a Audit) error {
	_, err := s.immediate(ctx, func(x executor) (bool, error) {
		cur, err := readOperatorSignIn(ctx, x)
		if err != nil {
			return false, err
		}
		var b SignInBinding
		if cur != nil {
			b = cur.Secret
		}
		k, err := getHostKey(ctx, x, ConsoleOIDCKeyID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return false, err
		}
		if b == (SignInBinding{}) && !k.HasValue() {
			return false, fmt.Errorf("the client secret of console sign-in: %w", ErrNotFound)
		}
		if _, err := x.ExecContext(ctx, `UPDATE operator_signin SET secret_issuer='', secret_client_id='' WHERE id=1`); err != nil {
			return false, err
		}
		return true, deleteConsoleOIDC(ctx, x, b, a)
	})
	return err
}

// ClientToken is a client token without its value (rule 34). Its hash is stored apart and never read back.
type ClientToken struct {
	ID           string
	Name         string
	Scope        string
	CreatedAt    time.Time
	CreatedBy    string
	ExpiresAt    time.Time // zero: until it is revoked
	LastUsedAt   time.Time // zero: never used
	LastUsedFrom string
}

const tokenCols = `id,name,scope,created_at,created_by,expires_at,last_used_at,last_used_from`

func scanToken(sc interface{ Scan(...any) error }) (ClientToken, error) {
	var t ClientToken
	var created, used int64
	var expires sql.NullInt64
	if err := sc.Scan(&t.ID, &t.Name, &t.Scope, &created, &t.CreatedBy, &expires, &used, &t.LastUsedFrom); err != nil {
		return ClientToken{}, err
	}
	t.CreatedAt = fromUnix(created)
	if expires.Valid {
		t.ExpiresAt = fromUnix(expires.Int64)
	}
	if used != 0 {
		t.LastUsedAt = fromUnix(used)
	}
	return t, nil
}

// CreateClientToken stores t with the SHA-256 hash of its value and writes token.create in one write transaction. It
// gives t its ID. A taken name returns ErrExists, and a host with MaxClientTokens tokens, expired ones included,
// returns ErrTokenLimit; both change nothing (rules 35 and 36).
func (s *Store) CreateClientToken(ctx context.Context, t ClientToken, hash []byte, a Audit) (ClientToken, error) {
	t.ID = newFlatID()
	_, err := s.immediate(ctx, func(x executor) (bool, error) {
		var taken bool
		var count int
		if err := x.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM client_tokens WHERE name=?), (SELECT COUNT(*) FROM client_tokens)`, t.Name).Scan(&taken, &count); err != nil {
			return false, err
		}
		if taken {
			return false, fmt.Errorf("token %q %w", t.Name, ErrExists)
		}
		if count >= MaxClientTokens {
			return false, ErrTokenLimit
		}
		var expires any
		if !t.ExpiresAt.IsZero() {
			expires = unix(t.ExpiresAt)
		}
		if _, err := x.ExecContext(ctx, `INSERT INTO client_tokens (id,name,scope,hash,created_at,created_by,expires_at) VALUES (?,?,?,?,?,?,?)`,
			t.ID, t.Name, t.Scope, hash, unix(t.CreatedAt), t.CreatedBy, expires); err != nil {
			return false, err
		}
		e := a.event(AuditTokenCreate)
		e.Name = t.Name
		var at any
		if !t.ExpiresAt.IsZero() {
			at = t.ExpiresAt.UTC().Format(time.RFC3339)
		}
		e.Data = auditJSON(map[string]any{"name": t.Name, "scope": t.Scope, "expires_at": at})
		return true, appendAudit(ctx, x, e)
	})
	if err != nil {
		return ClientToken{}, err
	}
	return t, nil
}

// ListClientTokens returns every client token, expired ones included, by name.
func (s *Store) ListClientTokens(ctx context.Context) ([]ClientToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenCols+` FROM client_tokens ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ClientToken{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ClientTokenByHash returns the token whose value has the SHA-256 hash, or ErrNotFound. It does not check the expiry.
func (s *Store) ClientTokenByHash(ctx context.Context, hash []byte) (ClientToken, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM client_tokens WHERE hash=?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return ClientToken{}, ErrNotFound
	}
	return t, err
}

// TouchClientToken records that the token id was used at now from the network arrival (rule 44), unless a use within
// interval before now is recorded already. Of two concurrent calls only one writes.
func (s *Store) TouchClientToken(ctx context.Context, id, arrival string, now time.Time, interval time.Duration) error {
	_, err := s.db.ExecContext(ctx, `UPDATE client_tokens SET last_used_at=?, last_used_from=? WHERE id=? AND last_used_at<=?`,
		unix(now), arrival, id, unix(now.Add(-interval)))
	return err
}

// RevokeClientToken removes the token name and writes token.revoke in one write transaction (rule 46). A name that no
// token has returns ErrNotFound and changes nothing.
func (s *Store) RevokeClientToken(ctx context.Context, name string, a Audit) (ClientToken, error) {
	var t ClientToken
	_, err := s.immediate(ctx, func(x executor) (bool, error) {
		var err error
		t, err = scanToken(x.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM client_tokens WHERE name=?`, name))
		if errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("token %q: %w", name, ErrNotFound)
		}
		if err != nil {
			return false, err
		}
		if _, err := x.ExecContext(ctx, `DELETE FROM client_tokens WHERE id=?`, t.ID); err != nil {
			return false, err
		}
		e := a.event(AuditTokenRevoke)
		e.Name = t.Name
		e.Data = auditJSON(map[string]any{"name": t.Name, "scope": t.Scope})
		return true, appendAudit(ctx, x, e)
	})
	if err != nil {
		return ClientToken{}, err
	}
	return t, nil
}
