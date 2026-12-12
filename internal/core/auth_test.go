package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/ostest"
	"github.com/gosuda/flats/internal/store"
)

// Each allowlist entry is normalized or refused by rule 14.
func TestOperatorEntry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want, refused string }{
		{"Ann@Example.COM", "ann@example.com", ""},
		{"sub:AbC|42", "sub:AbC|42", ""},
		{"sub:" + strings.Repeat("s", 256), "sub:" + strings.Repeat("s", 256), ""},
		{"@example.com", "", "domain entries are not supported"},
		{"a@b@example.com", "", "neither an email address"},
		{"ann@", "", "neither an email address"},
		{"ann.example.com", "", "neither an email address"},
		{"sub:", "", "has no subject"},
		{"sub:" + strings.Repeat("s", 257), "", "more than 256 bytes"},
		{strings.Repeat("a", 250) + "@b.com", strings.Repeat("a", 250) + "@b.com", ""},
		{strings.Repeat("a", 251) + "@b.com", "", "more than 256 bytes"},
		{"ann smith@example.com", "", "not visible ASCII"},
		{"sub:a b", "", "not visible ASCII"},
		{"änn@example.com", "", "not visible ASCII"},
		{"", "", "neither an email address"},
	} {
		got, err := operatorEntry(c.in)
		if c.refused == "" && (err != nil || got != c.want) {
			t.Errorf("%.40q = %q, %v; want %q", c.in, got, err, c.want)
		}
		if c.refused != "" && (err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.refused)) {
			t.Errorf("%.40q = %q, %v; want a refusal with %q", c.in, got, err, c.refused)
		}
	}
}

// The commands of the setting: the host-command check, the limits of rules 13 and 14, unchanged settings, the changes
// of the allowlist and off (rules 12 to 17).
func TestOperatorSignInCommands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newTestService(t)
	set := func(in OIDCSetting) (ActionResult, error) { return s.SetOperatorSignIn(ctx, in, ViaCLI) }
	good := OIDCSetting{Issuer: " https://idp.example.com/ ", ClientID: "flats", Allow: []string{"Ann@Example.com", "ann@example.com", "sub:42"}}
	if _, err := s.SetOperatorSignIn(ctx, good, ViaAPI); !errors.Is(err, ErrForbidden) {
		t.Fatalf("via api = %v", err)
	}
	var many []string
	for i := range 101 {
		many = append(many, fmt.Sprintf("u%d@example.com", i))
	}
	for _, c := range []struct {
		in   OIDCSetting
		want string
	}{
		{OIDCSetting{Issuer: "http://idp.example.com", ClientID: "c", Allow: []string{"a@b"}}, "must be an https URL"},
		{OIDCSetting{Issuer: "https://u:p@idp.example.com", ClientID: "c", Allow: []string{"a@b"}}, "without user information"},
		{OIDCSetting{Issuer: "https://idp.example.com", ClientID: strings.Repeat("c", 257), Allow: []string{"a@b"}}, "more than 256 bytes"},
		{OIDCSetting{Issuer: "https://idp.example.com", ClientID: "c"}, "at least one entry"},
		{OIDCSetting{Issuer: "https://idp.example.com", ClientID: "c", Allow: many}, "101 entries"},
		{OIDCSetting{Issuer: "https://idp.example.com", ClientID: "c", Allow: []string{"@example.com"}}, "domain"},
	} {
		if _, err := set(c.in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v; want %q", err, c.want)
		}
	}
	res, err := set(good)
	if err != nil || !strings.Contains(res.Message, "issuer https://idp.example.com, client ID flats, 2 allowlist entries (sequence 1)") || !strings.Contains(res.Message, NotRequiredYet) {
		t.Fatalf("set = %+v, %v", res, err)
	}
	if res, err := set(good); err != nil || res.Message != "console sign-in unchanged (sequence 1)" {
		t.Fatalf("set again = %+v, %v", res, err)
	}
	change := func(add, remove []string) (ActionResult, error) {
		return s.ChangeOperatorAllow(ctx, AllowChange{Add: add, Remove: remove}, ViaCLI)
	}
	for _, c := range []struct {
		add, remove []string
		kind        error
		want        string
	}{
		{nil, nil, ErrInvalid, "at least one"},
		{[]string{"bob@example.com"}, []string{"BOB@example.com"}, ErrInvalid, "both added and removed"},
		{nil, []string{"zed@example.com"}, ErrInvalid, "not on the allowlist"},
		{nil, []string{"ann@example.com", "sub:42"}, ErrInvalid, "at least one entry"},
	} {
		if _, err := change(c.add, c.remove); !errors.Is(err, c.kind) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("add %v, remove %v = %v; want %q", c.add, c.remove, err, c.want)
		}
	}
	if res, err := change([]string{"Bob@Example.com"}, []string{"ANN@example.com"}); err != nil || res.Message != "console sign-in allowlist changed: 2 entries (sequence 2)" {
		t.Fatalf("change = %+v, %v", res, err)
	}
	if res, err := change([]string{"sub:42"}, nil); err != nil || !strings.Contains(res.Message, "unchanged") {
		t.Fatalf("an entry on the list = %+v, %v", res, err)
	}
	v, err := s.AuthStatus(ctx)
	if err != nil || v.OIDC == nil || v.OIDC.Issuer != "https://idp.example.com" || strings.Join(v.OIDC.Allow, ",") != "bob@example.com,sub:42" || v.OIDC.Seq != 2 ||
		v.OIDC.ClientSecret != nil || v.OIDC.LastCheck != nil || v.Loopback != "open" {
		t.Fatalf("AuthStatus = %+v, %v", v, err)
	}
	if res, err := s.OperatorSignInOff(ctx, ViaCLI); err != nil || res.Message != "console sign-in is off" {
		t.Fatalf("off = %+v, %v", res, err)
	}
	if res, err := s.OperatorSignInOff(ctx, ViaCLI); err != nil || res.Message != "console sign-in is already off" {
		t.Fatalf("off again = %+v, %v", res, err)
	}
	if _, err := change([]string{"bob@example.com"}, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("a change while off = %v", err)
	}
	if v, err := s.AuthStatus(ctx); err != nil || v.OIDC != nil || v.Loopback != "open" {
		t.Fatalf("AuthStatus after off = %+v, %v", v, err)
	}
}

// The client secret is sealed as the operator key console-oidc, which the host key opens; its binding shows in the
// status and no message or row holds the value (rule 15).
func TestConsoleOIDCSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, dir := newTestService(t)
	const value = "very-distinct-client-secret-7781"
	if _, err := s.SetConsoleOIDCSecret(ctx, value, "https://idp.example.com", "flats", ViaCLI); !errors.Is(err, ErrConflict) {
		t.Fatalf("a secret while off = %v", err)
	}
	if _, err := s.SetOperatorSignIn(ctx, OIDCSetting{Issuer: "https://idp.example.com", ClientID: "flats", Allow: []string{"ann@example.com"}}, ViaCLI); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetConsoleOIDCSecret(ctx, value, "https://idp.example.com", "flats", ViaAPI); !errors.Is(err, ErrForbidden) {
		t.Fatalf("via api = %v", err)
	}
	if _, err := s.SetConsoleOIDCSecret(ctx, "with space", "https://idp.example.com", "flats", ViaCLI); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a value with a space = %v", err)
	}
	res, err := s.SetConsoleOIDCSecret(ctx, value, "https://idp.example.com/", "flats", ViaCLI)
	if err != nil || res.Message != "the console sign-in client secret is stored for issuer https://idp.example.com and client ID flats" {
		t.Fatalf("set = %+v, %v", res, err)
	}
	got, k, err := StoredHostKey(ctx, NewKeyFile(dir, ""), s.st, HostKeyConsoleOIDC)
	if err != nil || got != value || k.Source != KeySourceCLI || k.KeyID != s.secretKeyID {
		t.Fatalf("the stored key = %q, %+v, %v", got, k, err)
	}
	if res, err := s.SetConsoleOIDCSecret(ctx, value, "https://other.example.com", "flats", ViaCLI); err != nil || !strings.Contains(res.Message, "so sign-in will not send it") {
		t.Fatalf("another binding = %+v, %v", res, err)
	}
	v, err := s.AuthStatus(ctx)
	if err != nil || v.OIDC.ClientSecret == nil || *v.OIDC.ClientSecret != (ClientSecretView{Issuer: "https://other.example.com", ClientID: "flats", Stored: true, UpdatedAt: v.OIDC.ClientSecret.UpdatedAt}) || v.OIDC.ClientSecret.UpdatedAt == nil || v.OIDC.Seq != 1 {
		t.Fatalf("AuthStatus = %+v, %v", v.OIDC, err)
	}
	if res, err := s.DeleteConsoleOIDCSecret(ctx, ViaCLI); err != nil || !strings.Contains(res.Message, "removed") {
		t.Fatalf("rm = %+v, %v", res, err)
	}
	if _, err := s.DeleteConsoleOIDCSecret(ctx, ViaCLI); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rm again = %v", err)
	}
	if rows, err := s.st.ListHostKeys(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("after rm: %+v, %v", rows, err)
	}
	for _, name := range []string{"flats.db", "flats.db-wal"} {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); strings.Contains(string(b), value) {
			t.Errorf("%s holds the value", name)
		}
	}
}

// allow, off and secret rm take only the channel cli, as set and secret set do. Through any other channel each is
// refused and changes no row, audit entry or secret (rules 16 and 38).
func TestSignInChangesRefuseOtherChannels(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, dir := newTestService(t)
	if _, err := s.SetOperatorSignIn(ctx, OIDCSetting{Issuer: "https://idp.example.com", ClientID: "flats", Allow: []string{"ann@example.com"}}, ViaCLI); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetConsoleOIDCSecret(ctx, "client-secret-for-the-channel-test", "https://idp.example.com", "flats", ViaCLI); err != nil {
		t.Fatal(err)
	}
	state := func() (store.AuthState, []store.HostKey, int) {
		t.Helper()
		st, err := s.st.GetAuth(ctx)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := s.st.ListHostKeys(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st, keys, len(auditOf(t, dir))
	}
	st, keys, events := state()
	for _, via := range []Via{ViaAPI, ViaMCP, ViaConsole, ViaSystem, ViaPublicInstance, ViaAutopilot} {
		for _, c := range []struct {
			command string
			run     func() (ActionResult, error)
		}{
			{"oidc allow", func() (ActionResult, error) {
				return s.ChangeOperatorAllow(ctx, AllowChange{Add: []string{"bob@example.com"}}, via)
			}},
			{"oidc off", func() (ActionResult, error) { return s.OperatorSignInOff(ctx, via) }},
			{"oidc secret rm", func() (ActionResult, error) { return s.DeleteConsoleOIDCSecret(ctx, via) }},
		} {
			if res, err := c.run(); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "flats auth "+c.command) {
				t.Errorf("%s via %s = %+v, %v; want a refusal", c.command, via, res, err)
			}
		}
	}
	if st2, keys2, events2 := state(); !reflect.DeepEqual(st2, st) || !reflect.DeepEqual(keys2, keys) || events2 != events {
		t.Errorf("after the refusals: %+v, %d keys, %d audit entries; before: %+v, %d keys, %d audit entries", st2, len(keys2), events2, st, len(keys), events)
	}
}

// A token: its value has the form of rule 34 and is answered once; the name, scope and expiry rules; a valid token is
// valid until it expires or is revoked, and the three look the same (rules 34 to 38 and 67).
func TestClientTokenCommands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newTestService(t)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.CreateClientToken(ctx, TokenRequest{Name: "ci", Scope: "agent"}, ViaAPI); !errors.Is(err, ErrForbidden) {
		t.Fatalf("via api = %v", err)
	}
	for _, c := range []TokenRequest{
		{Name: "", Scope: "agent"}, {Name: "CI", Scope: "agent"}, {Name: "-ci", Scope: "agent"}, {Name: strings.Repeat("a", 65), Scope: "agent"},
		{Name: "ci", Scope: "write"}, {Name: "ci", Scope: ""},
		{Name: "ci", Scope: "agent", Expires: "59m"}, {Name: "ci", Scope: "agent", Expires: "732d"}, {Name: "ci", Scope: "agent", Expires: "-1d"},
		{Name: "ci", Scope: "agent", Expires: "99999999999999d"}, {Name: "ci", Scope: "agent", Expires: "2028-12-10T10:00:00Z"}, {Name: "ci", Scope: "agent", Expires: "soon"},
		// 213505 days in nanoseconds wraps to about 24 hours, and -213503 days to about 23 hours, inside the bounds of
		// rule 36.
		{Name: "ci", Scope: "agent", Expires: "213505d"}, {Name: "ci", Scope: "agent", Expires: "-213503d"},
	} {
		if _, err := s.CreateClientToken(ctx, c, ViaCLI); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v = %v", c, err)
		}
	}
	tok, err := s.CreateClientToken(ctx, TokenRequest{Name: "ci.bot-1", Scope: "read", Expires: "1h"}, ViaCLI)
	if err != nil || tok.Name != "ci.bot-1" || tok.Scope != "read" || tok.CreatedBy != "cli" || tok.ExpiresAt == nil || !tok.ExpiresAt.Equal(now.Add(time.Hour)) || tok.Expired {
		t.Fatalf("create = %+v, %v", tok, err)
	}
	raw, ok := strings.CutPrefix(tok.Value, ClientTokenPrefix)
	if b, err := base64.RawURLEncoding.DecodeString(raw); !ok || err != nil || len(b) != 32 {
		t.Fatalf("value %q: %d bytes, %v", tok.Value, len(b), err)
	}
	for _, c := range []TokenRequest{{Name: "a", Scope: "agent", Expires: "731d"}, {Name: "b", Scope: "agent", Expires: "2028-12-09T10:00:00Z"}, {Name: "c", Scope: "agent"}} {
		if _, err := s.CreateClientToken(ctx, c, ViaCLI); err != nil {
			t.Errorf("%+v = %v", c, err)
		}
	}
	if _, err := s.CreateClientToken(ctx, TokenRequest{Name: "ci.bot-1", Scope: "agent"}, ViaCLI); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "flats token revoke ci.bot-1") {
		t.Fatalf("a taken name = %v", err)
	}
	valid := func(v string) bool {
		t.Helper()
		_, ok, err := s.AuthenticateToken(ctx, v)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !valid(tok.Value) || valid(tok.Value+"x") || valid("flats_lc_"+raw) || valid(raw) {
		t.Fatal("AuthenticateToken takes the wrong values")
	}
	now = now.Add(time.Hour)
	if valid(tok.Value) {
		t.Fatal("an expired token is valid")
	}
	list, err := s.ListClientTokens(ctx)
	if err != nil || len(list) != 4 || list[3].Name != "ci.bot-1" || !list[3].Expired || list[2].ExpiresAt != nil || list[2].Expired {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if res, err := s.RevokeClientToken(ctx, "ci.bot-1", ViaCLI); err != nil || res.Message != "token ci.bot-1 revoked" {
		t.Fatalf("revoke = %+v, %v", res, err)
	}
	if _, err := s.RevokeClientToken(ctx, "ci.bot-1", ViaCLI); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoke again = %v", err)
	}
}

// The bounds of rules 14 and 35 on both sides: an allowlist of exactly 100 entries, by oidc set and by allow add, and
// not 101; a token name of 64 characters and not 65; a name that starts with '.' or '_' refused, as rule 35 lets a
// name start only with a letter or a digit, and those characters allowed after the first.
func TestSignInAndTokenBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newTestService(t)
	entries := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("u%03d@example.com", i))
		}
		return out
	}
	set := func(n int) (ActionResult, error) {
		return s.SetOperatorSignIn(ctx, OIDCSetting{Issuer: "https://idp.example.com", ClientID: "flats", Allow: entries(n)}, ViaCLI)
	}
	add := func(entry string) (ActionResult, error) {
		return s.ChangeOperatorAllow(ctx, AllowChange{Add: []string{entry}}, ViaCLI)
	}
	if res, err := set(100); err != nil || !strings.Contains(res.Message, " 100 allowlist entries") {
		t.Errorf("oidc set with 100 entries = %+v, %v", res, err)
	}
	if _, err := set(101); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "101 entries") {
		t.Errorf("oidc set with 101 entries = %v", err)
	}
	if _, err := set(99); err != nil {
		t.Fatalf("oidc set with 99 entries = %v", err)
	}
	if res, err := add("u099@example.com"); err != nil || !strings.Contains(res.Message, "changed: 100 entries") {
		t.Errorf("allow add of the entry that makes 100 = %+v, %v", res, err)
	}
	if _, err := add("u100@example.com"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "101 entries") {
		t.Errorf("allow add of the entry that makes 101 = %v", err)
	}
	for _, c := range []struct {
		what, name string
		ok         bool
	}{
		{"a name of 64 characters", strings.Repeat("a", 64), true},
		{"a name of 65 characters", strings.Repeat("b", 65), false},
		{"a name with '.', '_' and '-' after its first character", "0.c_i-1", true},
	} {
		_, err := s.CreateClientToken(ctx, TokenRequest{Name: c.name, Scope: "agent"}, ViaCLI)
		if c.ok != (err == nil) || (err != nil && !errors.Is(err, ErrInvalid)) {
			t.Errorf("%s = %v", c.what, err)
		}
	}
	for _, name := range []string{".ci", "_ci"} {
		if _, err := s.CreateClientToken(ctx, TokenRequest{Name: name, Scope: "agent"}, ViaCLI); !errors.Is(err, ErrInvalid) {
			t.Errorf("the name %q = %v", name, err)
		}
	}
}

// The host stores the SHA-256 hash of the whole value of a token (rules 34 and 39); the test computes it apart from the
// code that stores it.
func TestClientTokenHash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newTestService(t)
	tok, err := s.CreateClientToken(ctx, TokenRequest{Name: "ci", Scope: "agent"}, ViaCLI)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(tok.Value))
	if got, err := s.st.ClientTokenByHash(ctx, sum[:]); err != nil || got.Name != "ci" {
		t.Fatalf("the token by the SHA-256 of its value = %+v, %v", got, err)
	}
}

// The local credential file: a new value at each write, the port on the second line, mode 0600, removal; a file of
// another form is refused (rules 48 and 50).
func TestLocalCredentialFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, err := WriteLocalCredential(dir, 7878)
	if err != nil {
		t.Fatal(err)
	}
	b, err := WriteLocalCredential(dir, 49152)
	if err != nil || a == b || !strings.HasPrefix(b, LocalCredentialPrefix) || len(b) != len(LocalCredentialPrefix)+43 {
		t.Fatalf("second write = %q, %v (first %q)", b, err, a)
	}
	value, port, err := ReadLocalCredential(dir)
	if err != nil || value != b || port != 49152 {
		t.Fatalf("read = %q, %d, %v", value, port, err)
	}
	path := filepath.Join(dir, LocalCredentialFile)
	if fi, err := os.Stat(path); err != nil || ostest.WrongMode(fi, 0o600) {
		t.Fatalf("mode = %v, %v", fi.Mode(), err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Fatalf("a temporary file is left: %v", es)
	}
	if !SameCredential(b, b) || SameCredential(a, b) || SameCredential("", "") {
		t.Fatal("SameCredential")
	}
	for _, text := range []string{"flats_lc_x\n", "flats_lc_x\n0\n", "flats_tk_x\n80\n", "flats_lc_x\n70000\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadLocalCredential(dir); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%q = %v", text, err)
		}
	}
	if err := RemoveLocalCredential(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after remove: %v", err)
	}
	if err := RemoveLocalCredential(dir); err != nil {
		t.Fatalf("remove again = %v", err)
	}
	if _, err := WriteLocalCredential(filepath.Join(dir, "missing"), 1); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "missing", LocalCredentialFile)) {
		t.Fatalf("an unwritable directory = %v", err)
	}
}

// The local credential matches only whole: the held value without its last byte, with one byte more, with another last
// byte, and the bare prefix each differ from it (rule 49).
func TestSameCredentialTakesOnlyTheWholeValue(t *testing.T) {
	t.Parallel()
	held, err := WriteLocalCredential(t.TempDir(), 7878)
	if err != nil {
		t.Fatal(err)
	}
	if !SameCredential(held, held) {
		t.Fatal("the held value does not match itself")
	}
	other := "A"
	if strings.HasSuffix(held, other) {
		other = "B"
	}
	for _, c := range []struct{ what, sent string }{
		{"without its last byte", held[:len(held)-1]},
		{"with one more byte", held + "A"},
		{"with another last byte", held[:len(held)-1] + other},
		{"as the bare prefix", LocalCredentialPrefix},
	} {
		if SameCredential(c.sent, held) {
			t.Errorf("the held value %s matches", c.what)
		}
	}
}

// A start replaces a credential file that was left with a wider mode by a new file of mode 0600. The host never writes
// into the old file, so a reader sees the old or the new credential whole, and no temporary file is left (rule 48).
func TestLocalCredentialReplacesAnOldFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, LocalCredentialFile)
	if err := os.WriteFile(path, []byte(LocalCredentialPrefix+"old\n7878\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Chmod, unlike WriteFile, does not apply the umask.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	value, err := WriteLocalCredential(dir, 7879)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if ostest.WrongMode(fi, 0o600) {
		t.Errorf("the replaced file: mode %v, want 0600", fi.Mode())
	}
	// Windows reads the file ID of old by its path when it compares, so only Unix keeps the old inode to compare with.
	if !ostest.Windows && os.SameFile(old, fi) {
		t.Error("the new credential was written into the old file")
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Errorf("a temporary file is left: %v", es)
	}
	if got, port, err := ReadLocalCredential(dir); err != nil || got != value || port != 7879 {
		t.Errorf("read = %q, %d, %v", got, port, err)
	}
}
