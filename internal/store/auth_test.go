package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var hostCLI = Audit{Via: AuditViaCLI, Actor: "the host CLI"}

// A flats.db of schema 30 migrates to 31 (rule 77): host_keys takes console-oidc and keeps its rows, the rows of the
// sheet tables stay, the new tables and columns exist with the loopback open and no setting, session or token, nothing
// is audited, and a binary of schema 30 refuses the result.
func TestMigrationFromVersion30AddsAuthentication(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "flats.db")
	t.Run("build schema 30", func(t *testing.T) {
		withMigrations(t, migrationsThrough(30))
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`INSERT INTO host_keys(id,nonce,ciphertext,source,updated_at,last_error,key_id) VALUES('webhook-secret',X'0102',X'0304','cli',1000,'late','k1')`,
			`INSERT INTO approvals(id,flat,action,params,status,via,requested_at) VALUES('apr-1','app','delete','{}','pending','mcp',1000)`,
		} {
			if _, err := s.db.Exec(q); err != nil {
				t.Fatal(q, err)
			}
		}
		if _, err := s.db.Exec(`INSERT INTO host_keys(id,source,updated_at) VALUES('console-oidc','cli',1)`); err == nil {
			t.Fatal("schema 30 took console-oidc")
		}
		sheetRevisionFixture(t, s, "budget")
		if err := s.ContentTx(ctx, "budget", func(tx *ContentTx) error {
			if err := tx.PutSheetImport(ctx, "store", 1, "op", 2, "2026-11-13"); err != nil {
				return err
			}
			return tx.PutSheetRevTabs(ctx, 2, []SheetTabChange{{Tab: 1, Change: "added", NameAfter: "Sheet1"}})
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	})
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := Inspect(path); err != nil || info.Version != 31 || info.Version != latestVersion() {
		t.Fatalf("after: %+v, %v", info, err)
	}
	if n, ok, err := s.SheetImportByOp(ctx, "budget", "store", "op"); err != nil || !ok || n != 2 {
		t.Errorf("the sheet import: %d, %t, %v", n, ok, err)
	}
	if tabs, err := s.SheetRevTabs(ctx, "budget", 1, 2); err != nil || len(tabs) != 1 || len(tabs[2]) != 1 || tabs[2][0].NameAfter != "Sheet1" {
		t.Errorf("the sheet tabs: %v, %v", tabs, err)
	}
	k, err := s.GetHostKey(ctx, "webhook-secret")
	if err != nil || !bytes.Equal(k.Nonce, []byte{1, 2}) || !bytes.Equal(k.Ciphertext, []byte{3, 4}) || k.Source != "cli" || k.KeyID != "k1" || k.LastError != "late" || k.UpdatedAt != fromUnix(1000) {
		t.Fatalf("the kept row: %+v, %v", k, err)
	}
	if _, err := s.db.Exec(`INSERT INTO host_keys(id,source,updated_at) VALUES('console-oidc','cli',1)`); err != nil {
		t.Errorf("schema 31 refuses console-oidc: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO host_keys(id,source,updated_at) VALUES('other','cli',1)`); err == nil {
		t.Error("the check of the IDs took another value")
	}
	st, err := s.GetAuth(ctx)
	if err != nil || st.SignIn != nil || st.Loopback != "open" || st.Sessions != 0 || st.Tokens != 0 {
		t.Fatalf("GetAuth = %+v, %v", st, err)
	}
	var tokenID *string
	var requestedBy string
	if err := s.db.QueryRow(`SELECT requested_token_id, requested_by FROM approvals WHERE id='apr-1'`).Scan(&tokenID, &requestedBy); err != nil || tokenID != nil || requestedBy != "" {
		t.Fatalf("the approval: %v, %q, %v", tokenID, requestedBy, err)
	}
	if got := indexesOf(t, s, "operator_sessions"); !slices.Contains(got, "operator_sessions_expires_at") || !slices.Contains(got, "operator_sessions_created_at") {
		t.Errorf("operator_sessions indexes: %v", got)
	}
	for _, q := range []string{
		`INSERT INTO operator_signin(id,issuer,client_id,allow,seq,updated_at) VALUES(2,'https://a','c','["x@y"]',1,0)`,
		`INSERT INTO loopback_mode(id,mode,updated_at) VALUES(1,'closed',0) ON CONFLICT(id) DO UPDATE SET mode=excluded.mode`,
		`INSERT INTO client_tokens(id,name,scope,hash,created_at,created_by) VALUES('t','n','write',zeroblob(32),0,'cli')`,
		`INSERT INTO operator_sessions(hash,via,principal,address,created_at,expires_at) VALUES(zeroblob(32),'cookie','p','a',0,0)`,
	} {
		if _, err := s.db.Exec(q); err == nil {
			t.Errorf("a check took: %s", q)
		}
	}
	if got := allAudit(t, s); len(got) != 0 {
		t.Errorf("the migration wrote events: %v", auditKinds(got))
	}
	s.Close()
	t.Run("a binary of schema 30 refuses it", func(t *testing.T) {
		withMigrations(t, migrationsThrough(30))
		if _, err := Open(path); !errors.Is(err, ErrSchemaTooNew) {
			t.Errorf("Open = %v, want ErrSchemaTooNew", err)
		}
		if _, err := OpenAuditReader(path); !errors.Is(err, ErrSchemaTooNew) {
			t.Errorf("OpenAuditReader = %v, want ErrSchemaTooNew", err)
		}
	})
}

// setTo is an edit that replaces the setting.
func setTo(issuer, clientID string, allow ...string) func(*OperatorSignIn) (*OperatorSignIn, error) {
	return func(*OperatorSignIn) (*OperatorSignIn, error) {
		return &OperatorSignIn{Issuer: issuer, ClientID: clientID, Allow: allow}, nil
	}
}

func off(*OperatorSignIn) (*OperatorSignIn, error) { return nil, nil }

func consoleSecret(fill byte) HostKey {
	return HostKey{ID: ConsoleOIDCKeyID, Nonce: bytes.Repeat([]byte{fill}, 12), Ciphertext: bytes.Repeat([]byte{fill + 1}, 32), KeyID: "k1", Source: "cli", UpdatedAt: time.Now()}
}

// Each stored change raises the sequence by 1 and writes one row; an unchanged setting writes nothing; the secret keeps
// its binding across changes and does not raise the sequence; off removes the setting and the secret and keeps the
// loopback mode; a setting after off starts again at 1 (rules 12, 15, 17 and 73).
func TestEditOperatorSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := open(t)
	ed, err := s.EditOperatorSignIn(ctx, setTo("https://idp.example.com", "flats", "ann@example.com", "sub:42"), hostCLI)
	if err != nil || !ed.Changed || ed.From != nil || ed.To == nil || ed.To.Seq != 1 {
		t.Fatalf("set = %+v, %v", ed, err)
	}
	if ed, err := s.EditOperatorSignIn(ctx, setTo("https://idp.example.com", "flats", "ann@example.com", "sub:42"), hostCLI); err != nil || ed.Changed || ed.To.Seq != 1 {
		t.Fatalf("the same setting = %+v, %v", ed, err)
	}
	if rows := auditOf(t, s, AuditAuthOIDCSet); len(rows) != 1 {
		t.Fatalf("an unchanged setting wrote a row: %d rows", len(rows))
	}
	if err := s.PutConsoleOIDCSecret(ctx, consoleSecret(1), SignInBinding{Issuer: "https://idp.example.com", ClientID: "flats"}, hostCLI); err != nil {
		t.Fatal(err)
	}
	if err := s.PutConsoleOIDCSecret(ctx, consoleSecret(3), SignInBinding{Issuer: "https://old.example.com", ClientID: "flats"}, hostCLI); err != nil {
		t.Fatal(err)
	}
	ed, err = s.EditOperatorSignIn(ctx, func(cur *OperatorSignIn) (*OperatorSignIn, error) {
		return &OperatorSignIn{Issuer: "https://idp2.example.com", ClientID: cur.ClientID, Allow: []string{"bob@example.com", "sub:42"}}, nil
	}, hostCLI)
	if err != nil || !ed.Changed || ed.To.Seq != 2 || ed.To.Secret.Issuer != "https://old.example.com" {
		t.Fatalf("change = %+v, %v", ed, err)
	}
	st, err := s.GetAuth(ctx)
	if err != nil || st.SignIn == nil || st.SignIn.Seq != 2 || st.SignIn.Issuer != "https://idp2.example.com" || !slices.Equal(st.SignIn.Allow, []string{"bob@example.com", "sub:42"}) ||
		st.SignIn.Secret != (SignInBinding{Issuer: "https://old.example.com", ClientID: "flats"}) || !st.SecretStored || !st.SignIn.CheckedAt.IsZero() {
		t.Fatalf("GetAuth = %+v, %v", st, err)
	}
	var data []string
	for _, e := range auditOf(t, s, AuditAuthOIDCSet) {
		if e.Via != AuditViaCLI || e.Actor != "the host CLI" || e.Name != "" {
			t.Errorf("row %+v", e)
		}
		data = append(data, string(e.Data))
	}
	want := []string{
		`{"issuer":"https://idp.example.com","client_id":"flats","count":2,"added":["ann@example.com","sub:42"],"removed":[],"seq":1}`,
		`{"issuer":"https://idp2.example.com","client_id":"flats","count":2,"added":["bob@example.com"],"removed":["ann@example.com"],"seq":2}`,
	}
	if !slices.Equal(data, want) {
		t.Errorf("auth.oidc.set data = %q\nwant %q", data, want)
	}
	var keySet []string
	for _, e := range auditOf(t, s, AuditKeySet) {
		keySet = append(keySet, e.Name+" "+string(e.Data))
	}
	if want := []string{
		`console-oidc {"client_id":"flats","issuer":"https://idp.example.com","replaced":false}`,
		`console-oidc {"client_id":"flats","issuer":"https://old.example.com","replaced":true}`,
	}; !slices.Equal(keySet, want) {
		t.Errorf("key.set = %q\nwant %q", keySet, want)
	}

	if ed, err := s.EditOperatorSignIn(ctx, off, hostCLI); err != nil || !ed.Changed || ed.To != nil || ed.From.Seq != 2 {
		t.Fatalf("off = %+v, %v", ed, err)
	}
	st, err = s.GetAuth(ctx)
	if err != nil || st.SignIn != nil || st.SecretStored || st.Loopback != "open" {
		t.Fatalf("after off: %+v, %v", st, err)
	}
	if _, err := s.GetHostKey(ctx, ConsoleOIDCKeyID); !errors.Is(err, ErrNotFound) {
		t.Errorf("off kept the client secret: %v", err)
	}
	if got := auditKinds(allAudit(t, s)); !slices.Equal(got[len(got)-2:], []string{AuditKeyDelete, AuditAuthOIDCOff}) {
		t.Errorf("kinds = %v", got)
	}
	if rows := auditOf(t, s, AuditAuthOIDCOff); len(rows) != 1 || string(rows[0].Data) != `{"seq":3}` {
		t.Errorf("auth.oidc.off = %+v", rows)
	}
	if rows := auditOf(t, s, AuditKeyDelete); len(rows) != 1 || string(rows[0].Data) != `{"client_id":"flats","issuer":"https://old.example.com","reason":"removed"}` {
		t.Errorf("key.delete = %+v", rows)
	}
	if ed, err := s.EditOperatorSignIn(ctx, off, hostCLI); err != nil || ed.Changed || ed.From != nil || ed.To != nil {
		t.Fatalf("off again = %+v, %v", ed, err)
	}
	if err := s.PutConsoleOIDCSecret(ctx, consoleSecret(5), SignInBinding{Issuer: "https://idp.example.com", ClientID: "flats"}, hostCLI); !errors.Is(err, ErrNoOperatorSignIn) {
		t.Fatalf("a secret while off = %v", err)
	}
	if _, err := s.GetHostKey(ctx, ConsoleOIDCKeyID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a refused secret was stored: %v", err)
	}
	if ed, err := s.EditOperatorSignIn(ctx, setTo("https://idp.example.com", "flats", "ann@example.com"), hostCLI); err != nil || ed.To.Seq != 1 || ed.To.Secret != (SignInBinding{}) {
		t.Fatalf("set after off = %+v, %v", ed, err)
	}
	if n := len(allAudit(t, s)); n != 7 {
		t.Errorf("%d rows, want 7", n)
	}
}

// An edit that fails, and an audit write that fails, change nothing.
func TestEditOperatorSignInFailsWhole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := open(t)
	refuse := errors.New("refused")
	if _, err := s.EditOperatorSignIn(ctx, func(*OperatorSignIn) (*OperatorSignIn, error) { return nil, refuse }, hostCLI); !errors.Is(err, refuse) {
		t.Fatalf("err = %v", err)
	}
	failAudit(t, s)
	if _, err := s.EditOperatorSignIn(ctx, setTo("https://idp.example.com", "flats", "ann@example.com"), hostCLI); err == nil {
		t.Fatal("the change committed without its row")
	}
	if st, err := s.GetAuth(ctx); err != nil || st.SignIn != nil {
		t.Fatalf("GetAuth = %+v, %v", st, err)
	}
}

// A change of the issuer, secret rm and oidc off leave the loopback mode as it is (rule 12). The test stores strict,
// because open is the default and a reset to it would not show.
func TestSignInChangesKeepTheLoopbackMode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := open(t)
	if _, err := s.db.Exec(`UPDATE loopback_mode SET mode='strict' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	edit := func(f func(*OperatorSignIn) (*OperatorSignIn, error)) func() error {
		return func() error { _, err := s.EditOperatorSignIn(ctx, f, hostCLI); return err }
	}
	for _, step := range []struct {
		name string
		do   func() error
	}{
		{"set", edit(setTo("https://idp.example.com", "flats", "ann@example.com"))},
		{"secret set", func() error {
			return s.PutConsoleOIDCSecret(ctx, consoleSecret(1), SignInBinding{Issuer: "https://idp.example.com", ClientID: "flats"}, hostCLI)
		}},
		{"an issuer change", edit(setTo("https://idp2.example.com", "flats", "ann@example.com"))},
		{"secret rm", func() error { return s.DeleteConsoleOIDCSecret(ctx, hostCLI) }},
		{"off", edit(off)},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if st, err := s.GetAuth(ctx); err != nil || st.Loopback != "strict" {
			t.Fatalf("after %s: the loopback mode is %q, %v; want strict", step.name, st.Loopback, err)
		}
	}
}

// The last check of the issuer (rule 18) is of the issuer and client ID that it fetched: a change of either clears it,
// and a change of the allowlist keeps it. Nothing writes a check in this release, so the test stores one.
func TestEditOperatorSignInClearsTheLastCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := open(t)
	check := func() {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE operator_signin SET checked_at=5000, check_error='no answer' WHERE id=1`); err != nil {
			t.Fatal(err)
		}
	}
	set := func(issuer, clientID string, allow ...string) (time.Time, string) {
		t.Helper()
		if _, err := s.EditOperatorSignIn(ctx, setTo(issuer, clientID, allow...), hostCLI); err != nil {
			t.Fatal(err)
		}
		st, err := s.GetAuth(ctx)
		if err != nil || st.SignIn == nil {
			t.Fatalf("GetAuth = %+v, %v", st, err)
		}
		return st.SignIn.CheckedAt, st.SignIn.CheckError
	}
	set("https://idp.example.com", "flats", "ann@example.com")
	check()
	if at, msg := set("https://idp.example.com", "flats", "ann@example.com", "bob@example.com"); !at.Equal(fromUnix(5000)) || msg != "no answer" {
		t.Errorf("an allowlist change: the last check is %v %q; want it kept", at, msg)
	}
	if at, msg := set("https://idp.example.com", "flats-2", "ann@example.com"); !at.IsZero() || msg != "" {
		t.Errorf("a client ID change: the last check is %v %q; want none", at, msg)
	}
	check()
	if at, msg := set("https://idp2.example.com", "flats-2", "ann@example.com"); !at.IsZero() || msg != "" {
		t.Errorf("an issuer change: the last check is %v %q; want none", at, msg)
	}
}

// secret rm removes a binding that has no value, as `flats secret reset` leaves it, without a key.delete row, and
// answers ErrNotFound with neither (rule 15).
func TestDeleteConsoleOIDCSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := open(t)
	if err := s.DeleteConsoleOIDCSecret(ctx, hostCLI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nothing stored: %v", err)
	}
	if _, err := s.EditOperatorSignIn(ctx, setTo("https://idp.example.com", "flats", "ann@example.com"), hostCLI); err != nil {
		t.Fatal(err)
	}
	if err := s.PutConsoleOIDCSecret(ctx, consoleSecret(1), SignInBinding{Issuer: "https://idp.example.com", ClientID: "flats"}, hostCLI); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM host_keys WHERE ciphertext IS NOT NULL`); err != nil { // as reset does
		t.Fatal(err)
	}
	if st, err := s.GetAuth(ctx); err != nil || st.SecretStored || st.SignIn.Secret.Issuer == "" {
		t.Fatalf("a binding without a value: %+v, %v", st, err)
	}
	if err := s.DeleteConsoleOIDCSecret(ctx, hostCLI); err != nil {
		t.Fatal(err)
	}
	if st, err := s.GetAuth(ctx); err != nil || st.SignIn.Secret != (SignInBinding{}) || st.SignIn.Seq != 1 {
		t.Fatalf("after rm: %+v, %v", st, err)
	}
	if rows := auditOf(t, s, AuditKeyDelete); len(rows) != 0 {
		t.Errorf("a binding without a value wrote key.delete: %+v", rows)
	}
	if err := s.DeleteConsoleOIDCSecret(ctx, hostCLI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rm again: %v", err)
	}
}

// A change of 100 long entries fits into a row: the entries that do not fit are cut, with truncated.
func TestAuthOIDCSetDataFits(t *testing.T) {
	t.Parallel()
	var long []string
	for i := range 100 {
		long = append(long, fmt.Sprintf("sub:%03d%s", i, strings.Repeat("x", 250)))
	}
	data := authOIDCSetData(&OperatorSignIn{Allow: long[:50]}, &OperatorSignIn{Issuer: "https://" + strings.Repeat("i", 2040), ClientID: strings.Repeat("c", 256), Allow: long[50:], Seq: 9})
	if len(data) > MaxAuditData || !bytes.Contains(data, []byte(`"truncated":true`)) || !bytes.Contains(data, []byte(`"count":50`)) || !bytes.Contains(data, []byte(`"seq":9`)) {
		t.Fatalf("%d bytes: %.200s", len(data), data)
	}
}

func tokenHash(v string) []byte {
	h := sha256.Sum256([]byte(v))
	return h[:]
}

// Tokens: a name is unique, the host keeps at most 100, an expired token counts, a hash finds its token, revoke
// removes it, and the rows name the token and never hold its value or hash (rules 34 to 37, 46 and 73).
func TestClientTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := open(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	tok, err := s.CreateClientToken(ctx, ClientToken{Name: "ci", Scope: TokenScopeRead, CreatedAt: now, CreatedBy: "cli", ExpiresAt: now.Add(time.Hour)}, tokenHash("flats_tk_ci"), hostCLI)
	if err != nil || tok.ID == "" {
		t.Fatalf("create = %+v, %v", tok, err)
	}
	if _, err := s.CreateClientToken(ctx, ClientToken{Name: "ci", Scope: TokenScopeAgent, CreatedAt: now, CreatedBy: "cli"}, tokenHash("other"), hostCLI); !errors.Is(err, ErrExists) {
		t.Fatalf("a taken name = %v", err)
	}
	got, err := s.ClientTokenByHash(ctx, tokenHash("flats_tk_ci"))
	if err != nil || got != tok {
		t.Fatalf("by hash = %+v, %v; want %+v", got, err, tok)
	}
	if _, err := s.ClientTokenByHash(ctx, tokenHash("flats_tk_other")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown hash = %v", err)
	}
	for i := 1; i < MaxClientTokens; i++ {
		exp := time.Time{}
		if i == 1 {
			exp = now.Add(-time.Hour) // expired, and it still counts
		}
		if _, err := s.CreateClientToken(ctx, ClientToken{Name: fmt.Sprintf("t%d", i), Scope: TokenScopeAgent, CreatedAt: now, CreatedBy: "cli", ExpiresAt: exp}, tokenHash(fmt.Sprint(i)), hostCLI); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := s.CreateClientToken(ctx, ClientToken{Name: "over", Scope: TokenScopeAgent, CreatedAt: now, CreatedBy: "cli"}, tokenHash("over"), hostCLI); !errors.Is(err, ErrTokenLimit) {
		t.Fatalf("token 101 = %v", err)
	}
	list, err := s.ListClientTokens(ctx)
	if err != nil || len(list) != MaxClientTokens || list[0] != tok {
		t.Fatalf("list = %d, %v", len(list), err)
	}
	if r, err := s.RevokeClientToken(ctx, "ci", hostCLI); err != nil || r != tok {
		t.Fatalf("revoke = %+v, %v", r, err)
	}
	if _, err := s.RevokeClientToken(ctx, "ci", hostCLI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke again = %v", err)
	}
	if _, err := s.ClientTokenByHash(ctx, tokenHash("flats_tk_ci")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a revoked token = %v", err)
	}
	creates := auditOf(t, s, AuditTokenCreate)
	if len(creates) != MaxClientTokens || creates[0].Name != "ci" ||
		string(creates[0].Data) != fmt.Sprintf(`{"expires_at":%q,"name":"ci","scope":"read"}`, now.Add(time.Hour).Format(time.RFC3339)) ||
		string(creates[2].Data) != `{"expires_at":null,"name":"t2","scope":"agent"}` {
		t.Fatalf("token.create = %d rows, %+v", len(creates), creates[:3])
	}
	if rows := auditOf(t, s, AuditTokenRevoke); len(rows) != 1 || rows[0].Name != "ci" || string(rows[0].Data) != `{"name":"ci","scope":"read"}` || rows[0].Actor != "the host CLI" {
		t.Fatalf("token.revoke = %+v", rows)
	}
	for _, e := range allAudit(t, s) {
		if bytes.Contains(e.Data, []byte("flats_tk_")) {
			t.Errorf("a row holds a value: %s", e.Data)
		}
	}
}
