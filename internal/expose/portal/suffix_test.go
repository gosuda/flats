package portal

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/portal-tunnel/v2/portal/identity"
	"github.com/gosuda/portal-tunnel/v2/sdk"
	"github.com/gosuda/portal-tunnel/v2/types"
	"github.com/gosuda/portal-tunnel/v2/utils"

	"github.com/gosuda/flats/internal/ostest"
)

// The tests of docs/spec/portal-name-suffix.md. C1 to C12 are its completion criteria.

// suffixNet is a Net on dir whose fake exposures record the identity that the backend hands to the SDK.
func suffixNet(t *testing.T, dir string, on bool) (*Net, *fakeFactory) {
	t.Helper()
	return newTestNet(t, Config{Dir: dir, Discovery: true, NameSuffix: on})
}

// pinSuffix makes every draw return suffix, and counts the draws.
func pinSuffix(t *testing.T, suffix string) *int {
	t.Helper()
	draws := new(int)
	old := drawSuffix
	drawSuffix = func() string { *draws++; return suffix }
	t.Cleanup(func() { drawSuffix = old })
	return draws
}

// noDraw fails the test when the backend draws a suffix.
func noDraw(t *testing.T) {
	t.Helper()
	old := drawSuffix
	drawSuffix = func() string {
		t.Error("the backend drew a suffix")
		return "drawn000"
	}
	t.Cleanup(func() { drawSuffix = old })
}

func suffixFile(dir, slug string) string { return filepath.Join(dir, slug+".suffix") }

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// registered serves slug and returns the name of the identity that the backend handed to the SDK.
func registered(t *testing.T, n *Net, ff *fakeFactory, slug string) string {
	t.Helper()
	before := ff.count()
	if _, err := n.Serve(t.Context(), slug, hello("x"), false); err != nil {
		t.Fatal(err)
	}
	if ff.count() != before+1 {
		t.Fatalf("the open of %s made %d exposures, want 1", slug, ff.count()-before)
	}
	return ff.last(t).id.Name
}

// storedName is the name that the identity file of slug holds.
func storedName(t *testing.T, dir, slug string) string {
	t.Helper()
	id, err := identity.Parse([]byte(readFile(t, filepath.Join(dir, slug+".json"))))
	if err != nil {
		t.Fatal(err)
	}
	return id.Name
}

// C1 (rules 7, 9 and 10): the name is the slug, a hyphen and the content of the suffix file, for the shortest slug, the
// longest one, whose name has the 63 characters that a Portal name can have, and two lengths between them. The
// suffix is the real draw: every assertion compares with the file, so none depends on the value.
func TestNameSuffixRegistersTheSlugWithItsSuffix(t *testing.T) {
	valid := regexp.MustCompile(`^[0-9a-z]{8}$`)
	for _, length := range []int{3, 22, 23, 54} {
		t.Run(fmt.Sprintf("slug of %d characters", length), func(t *testing.T) {
			slug := "a" + strings.Repeat("b", length-1)
			dir := t.TempDir()
			n, ff := suffixNet(t, dir, true)
			name := registered(t, n, ff, slug)

			content := readFile(t, suffixFile(dir, slug))
			suffix, ok := strings.CutSuffix(content, "\n")
			if !ok || !valid.MatchString(suffix) {
				t.Fatalf("the suffix file holds %q, want 8 characters of 0-9a-z and a line feed", content)
			}
			if name != slug+"-"+suffix {
				t.Fatalf("registered %q, want %q", name, slug+"-"+suffix)
			}
			if len(name) != length+9 || len(name) > 63 {
				t.Fatalf("the name has %d characters", len(name))
			}
			if got, err := utils.NormalizeServiceName(name); err != nil || got != name {
				t.Fatalf("NormalizeServiceName(%q) = %q, %v", name, got, err)
			}
			if got := storedName(t, dir, slug); got != slug {
				t.Fatalf("the identity file holds the name %q, want the slug", got)
			}
		})
	}
}

// C2 (rules 12 to 14): the first open writes the file, a later backend on the same directory reads it and draws
// nothing, and a file that holds a valid suffix with white space around it wins.
func TestNameSuffixFile(t *testing.T) {
	dir := t.TempDir()
	draws := pinSuffix(t, "k3y0p1nn")
	n, ff := suffixNet(t, dir, true)
	if name := registered(t, n, ff, "blog"); name != "blog-k3y0p1nn" || *draws != 1 {
		t.Fatalf("registered %q after %d draws", name, *draws)
	}
	path := suffixFile(dir, "blog")
	if got := readFile(t, path); got != "k3y0p1nn\n" {
		t.Fatalf("the suffix file holds %q", got)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if ostest.WrongMode(fi, 0o600) {
		t.Fatalf("suffix file mode = %v, want 0600", fi.Mode().Perm())
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}

	noDraw(t)
	n, ff = suffixNet(t, dir, true)
	if name := registered(t, n, ff, "blog"); name != "blog-k3y0p1nn" {
		t.Fatalf("a second backend registered %q", name)
	}
	const padded = " \tz9z9z9z9\r\n"
	writeFile(t, suffixFile(dir, "docs"), padded)
	if name := registered(t, n, ff, "docs"); name != "docs-z9z9z9z9" {
		t.Fatalf("registered %q for a file with white space", name)
	}
	if got := readFile(t, suffixFile(dir, "docs")); got != padded {
		t.Fatalf("the backend rewrote the file to %q", got)
	}
}

// C3 (rule 16): each slug uses the file of its own slug. That is what a rename gives: the redirect route of the old
// slug keeps the old name, and the new slug draws a suffix of its own.
func TestNameSuffixBelongsToTheSlug(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, suffixFile(dir, "old"), "old00001\n")
	writeFile(t, suffixFile(dir, "other"), "other002\n")
	draws := pinSuffix(t, "drawn003")
	n, ff := suffixNet(t, dir, true)
	if name := registered(t, n, ff, "old"); name != "old-old00001" {
		t.Fatalf("old registered %q", name)
	}
	if name := registered(t, n, ff, "other"); name != "other-other002" {
		t.Fatalf("other registered %q", name)
	}
	if *draws != 0 {
		t.Fatalf("%d draws for slugs that have a file", *draws)
	}
	if name := registered(t, n, ff, "renamed"); name != "renamed-drawn003" || *draws != 1 {
		t.Fatalf("a slug without a file registered %q after %d draws", name, *draws)
	}
	for slug, want := range map[string]string{"old": "old00001\n", "other": "other002\n", "renamed": "drawn003\n"} {
		if got := readFile(t, suffixFile(dir, slug)); got != want {
			t.Fatalf("the suffix file of %s holds %q, want %q", slug, got, want)
		}
	}
}

// C4 and C8 (rules 16 and 17): what a deletion and a rename do in the backend leaves the suffix file, the identity
// file keeps the base name, and a served route keeps the name it registered.
func TestNameSuffixSurvivesStopAndRenewal(t *testing.T) {
	dir := t.TempDir()
	pinSuffix(t, "keep0001")
	n, ff := suffixNet(t, dir, true)
	if name := registered(t, n, ff, "blog"); name != "blog-keep0001" {
		t.Fatalf("registered %q", name)
	}
	path := suffixFile(dir, "blog")
	unchanged := func(after string) {
		t.Helper()
		if got := readFile(t, path); got != "keep0001\n" {
			t.Fatalf("after %s the suffix file holds %q", after, got)
		}
		if got := storedName(t, dir, "blog"); got != "blog" {
			t.Fatalf("after %s the identity file holds the name %q, want the base name", after, got)
		}
	}

	// A renewal on the served route: the entry keeps the name with the suffix.
	if _, renewed, err := n.RenewPortalIdentity(t.Context(), "blog"); err != nil || !renewed {
		t.Fatalf("RenewPortalIdentity = %v, %v", renewed, err)
	}
	unchanged("RenewPortalIdentity")
	if got := n.entry("blog").id.Name; got != "blog-keep0001" {
		t.Fatalf("after the renewal the served route holds the name %q", got)
	}

	if err := n.Stop("blog"); err != nil {
		t.Fatal(err)
	}
	unchanged("Stop")
	if _, renewed, err := RenewTokenSecretFile(dir, "blog"); err != nil || !renewed {
		t.Fatalf("RenewTokenSecretFile = %v, %v", renewed, err)
	}
	unchanged("RenewTokenSecretFile")

	// A later flat with the slug gets the same name.
	noDraw(t)
	if name := registered(t, n, ff, "blog"); name != "blog-keep0001" {
		t.Fatalf("a later open registered %q", name)
	}
}

// C8 (rule 17): the write that keeps the token secret (sign-in rule 36) stores the base name, never the suffix. The
// gate and the access links of the route use the identity under the name it registered, because the SDK derives
// their keys from the name and the address. So a session survives a restart that keeps the suffix, and a change of
// the key ends it (rule 25).
func TestNameSuffixWithSignIn(t *testing.T) {
	dir := t.TempDir()
	old := writeIdentityWithoutSecret(t, dir, "app")
	pinSuffix(t, "gate0001")
	n, ff := suffixNet(t, dir, true)
	var flat flatRecorder
	v, _ := serveGated(t, n, ff, flat.handler("flat"), credentialGate(1, "guest"))

	id := ff.last(t).id
	if id.Name != "app-gate0001" || id.Address != old.Address {
		t.Fatalf("registered %q with the address %q, want app-gate0001 with %q", id.Name, id.Address, old.Address)
	}
	stored := func(after string) {
		t.Helper()
		address, secret := storedTokenSecret(t, filepath.Join(dir, "app.json"))
		if secret == "" || address != old.Address {
			t.Fatalf("after %s the identity file has the address %q and the token secret %q", after, address, secret)
		}
		if got := storedName(t, dir, "app"); got != "app" {
			t.Fatalf("after %s the identity file holds the name %q, want the base name", after, got)
		}
	}
	stored("the first open")
	signInWith(t, n, v, "guest")
	wantFlat(t, v, "/", "flat /")

	// A restart with the key on keeps the name, so the session from before it is accepted.
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	noDraw(t)
	n, ff = suffixNet(t, dir, true)
	v2, _ := serveGated(t, n, ff, flat.handler("restarted"), credentialGate(1, "guest"))
	v2.Cookies = v.Cookies
	wantFlat(t, v2, "/", "restarted /")

	// A renewal ends the session, a new link works, and the file still holds the base name.
	if _, renewed, err := n.RenewPortalIdentity(t.Context(), "app"); err != nil || !renewed {
		t.Fatalf("RenewPortalIdentity = %v, %v", renewed, err)
	}
	stored("the renewal")
	wantLogin(t, v2, "/")
	signInWith(t, n, v2, "guest")
	wantFlat(t, v2, "/", "restarted /")

	// A start with the key off registers the base name: the session of the name with the suffix is refused.
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	n, ff = suffixNet(t, dir, false)
	v3, _ := serveGated(t, n, ff, flat.handler("plain"), credentialGate(1, "guest"))
	if name := ff.last(t).id.Name; name != "app" {
		t.Fatalf("with the key off the backend registered %q", name)
	}
	v3.Cookies = v2.Cookies
	wantLogin(t, v3, "/")
	stored("the start with the key off")
}

// C5 and C12 (rules 6 and 15): a backend with the key off registers the base name and leaves the file alone, so the
// key on again gives the first name.
func TestNameSuffixOffKeepsTheFile(t *testing.T) {
	dir := t.TempDir()
	pinSuffix(t, "first001")
	n, ff := suffixNet(t, dir, true)
	if name := registered(t, n, ff, "blog"); name != "blog-first001" {
		t.Fatalf("registered %q", name)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}

	noDraw(t)
	n, ff = suffixNet(t, dir, false)
	if name := registered(t, n, ff, "blog"); name != "blog" {
		t.Fatalf("with the key off the backend registered %q", name)
	}
	if got := readFile(t, suffixFile(dir, "blog")); got != "first001\n" {
		t.Fatalf("with the key off the suffix file holds %q", got)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}

	n, ff = suffixNet(t, dir, true)
	if name := registered(t, n, ff, "blog"); name != "blog-first001" {
		t.Fatalf("with the key on again the backend registered %q", name)
	}
}

// C12 (rules 6 and 15): with the key off the name is the slug, and the backend makes no suffix file and reads none.
func TestNameSuffixOffByDefault(t *testing.T) {
	dir := t.TempDir()
	noDraw(t)
	n, ff := newTestNet(t, Config{Dir: dir, Discovery: true})
	if name := registered(t, n, ff, "blog"); name != "blog" {
		t.Fatalf("registered %q", name)
	}
	// A file that the key would refuse is not read.
	writeFile(t, suffixFile(dir, "docs"), "NOT A SUFFIX")
	if name := registered(t, n, ff, "docs"); name != "docs" {
		t.Fatalf("registered %q", name)
	}
	if got := readFile(t, suffixFile(dir, "docs")); got != "NOT A SUFFIX" {
		t.Fatalf("the backend changed the file to %q", got)
	}
	if _, err := os.Stat(suffixFile(dir, "blog")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a suffix file exists with the key off: %v", err)
	}
}

// C6 (rules 12 and 13): a suffix file that the backend cannot use fails the open before the SDK gets a call. The
// backend never replaces such a file, because a new suffix changes the address.
func TestNameSuffixRefusesAnUnusableFile(t *testing.T) {
	writeFails := errors.New("write-refused")
	for _, tc := range []struct {
		name    string
		content string // the file before the open, when prepare is nil
		prepare func(t *testing.T, path string)
		kept    bool // the path still holds content after the open
	}{
		{name: "7 characters", content: "abcdefg\n", kept: true},
		{name: "9 characters", content: "abcdefghi\n", kept: true},
		{name: "an uppercase letter", content: "Abcdefgh\n", kept: true},
		{name: "empty", content: "", kept: true},
		{name: "a directory", prepare: func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a write that fails", prepare: func(t *testing.T, path string) {
			old := writeSuffixFile
			writeSuffixFile = func(string, []byte) error { return writeFails }
			t.Cleanup(func() { writeSuffixFile = old })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := suffixFile(dir, "blog")
			if tc.prepare != nil {
				tc.prepare(t, path)
			} else {
				writeFile(t, path, tc.content)
			}
			pinSuffix(t, "never001")
			n, ff := suffixNet(t, dir, true)
			_, err := n.Serve(t.Context(), "blog", hello("x"), false)
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("Serve = %v, want an error that names %s", err, path)
			}
			if ff.count() != 0 || n.entry("blog") != nil {
				t.Fatalf("the refused open made %d exposures", ff.count())
			}
			if tc.kept {
				if got := readFile(t, path); got != tc.content {
					t.Fatalf("the backend replaced the file with %q", got)
				}
			}
			if tc.name == "a write that fails" {
				if !errors.Is(err, writeFails) {
					t.Fatalf("Serve = %v, want the write error", err)
				}
				if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("a suffix file exists after the failed write: %v", statErr)
				}
			}
		})
	}
}

// writeIdentityNamed writes the identity file of slug with name as the name of the identity, as an operator who edits
// the file can.
func writeIdentityNamed(t *testing.T, dir, slug, name string) {
	t.Helper()
	id, err := identity.Generate(name)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := identity.Marshal(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := utils.CreatePrivateFile(filepath.Join(dir, slug+".json"), raw); err != nil {
		t.Fatal(err)
	}
}

// C7 (rules 8 and 10): the base name is the name of the identity as the SDK loaded it. A base name that leaves no
// room for the suffix fails the open, and an identity without a name gets no suffix and no suffix file.
func TestNameSuffixBaseName(t *testing.T) {
	long := "a" + strings.Repeat("b", 54) // 55 characters: one more than a slug can have
	t.Run("a base name of 55 characters", func(t *testing.T) {
		dir := t.TempDir()
		writeIdentityNamed(t, dir, "blog", long)
		pinSuffix(t, "long0001")
		n, ff := suffixNet(t, dir, true)
		_, err := n.Serve(t.Context(), "blog", hello("x"), false)
		if err == nil || !strings.Contains(err.Error(), long+"-long0001") || !strings.Contains(err.Error(), "portal.name_suffix") {
			t.Fatalf("Serve = %v, want an error that names the name and the key", err)
		}
		if ff.count() != 0 || n.entry("blog") != nil {
			t.Fatalf("the refused open made %d exposures", ff.count())
		}
	})
	t.Run("the same base name with the key off", func(t *testing.T) {
		dir := t.TempDir()
		writeIdentityNamed(t, dir, "blog", long)
		n, ff := suffixNet(t, dir, false)
		if name := registered(t, n, ff, "blog"); name != long {
			t.Fatalf("registered %q, want the name of the identity file", name)
		}
	})
	t.Run("an edited base name", func(t *testing.T) {
		dir := t.TempDir()
		writeIdentityNamed(t, dir, "blog", "journal")
		pinSuffix(t, "base0001")
		n, ff := suffixNet(t, dir, true)
		if name := registered(t, n, ff, "blog"); name != "journal-base0001" {
			t.Fatalf("registered %q, want the name of the identity file with the suffix", name)
		}
		if got := readFile(t, suffixFile(dir, "blog")); got != "base0001\n" {
			t.Fatalf("the suffix file of the slug holds %q", got)
		}
	})
	t.Run("no base name", func(t *testing.T) {
		dir := t.TempDir()
		writeIdentityNamed(t, dir, "blog", "")
		writeIdentityNamed(t, dir, "docs", "")
		writeFile(t, suffixFile(dir, "blog"), "NOT A SUFFIX")
		noDraw(t)
		n, ff := suffixNet(t, dir, true)
		if name := registered(t, n, ff, "blog"); name != "" {
			t.Fatalf("registered %q for an identity without a name", name)
		}
		if got := readFile(t, suffixFile(dir, "blog")); got != "NOT A SUFFIX" {
			t.Fatalf("the backend changed the file to %q", got)
		}
		if name := registered(t, n, ff, "docs"); name != "" {
			t.Fatalf("registered %q for an identity without a name", name)
		}
		if _, err := os.Stat(suffixFile(dir, "docs")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a suffix file exists for an identity without a name: %v", err)
		}
	})
}

// C9 (rules 18 and 19): Flats shows the host that a relay reports for the name it registered. The relay status is set
// by the test from the name that the backend handed to the SDK. That a relay derives the host from the name is a fact
// of the relay, which TestE2ENameSuffix covers.
func TestNameSuffixShowsTheReportedHost(t *testing.T) {
	dir := t.TempDir()
	pinSuffix(t, "show0001")
	n, ff := newTestNet(t, Config{Dir: dir, Relays: []string{"https://relay.example"}, NameSuffix: true})
	// The alias memory from before the change of the key: the name without the suffix.
	writeFile(t, n.aliasPath("blog"), `{"https://relay.example":"https://blog.relay.example"}`+"\n")
	name := registered(t, n, ff, "blog")
	if name != "blog-show0001" {
		t.Fatalf("registered %q", name)
	}
	canonical := "https://" + name + "-0123456789abcdef0123456789abcdef01234567.relay.example"
	alias := "https://" + name + ".relay.example"
	ff.last(t).set(sdk.RelayStatus{RelayURL: "https://relay.example", PublicURL: canonical, AliasURL: alias, State: sdk.RelayReady})

	waitFor(t, func() bool { return n.URL("blog") == alias })
	if got := n.URLs("blog"); !slices.Equal(got, []string{alias}) {
		t.Fatalf("URLs = %v", got)
	}
	waitFor(t, func() bool {
		b, err := os.ReadFile(n.aliasPath("blog"))
		return err == nil && bytes.Contains(b, []byte(`"`+alias+`"`))
	})
	st := n.Status()
	if len(st.Hosts) != 1 || st.Hosts[0].Host != "blog" || st.Hosts[0].URL != alias || st.Hosts[0].State != "ready" {
		t.Fatalf("status hosts = %+v", st.Hosts)
	}
	// The alias of the new name replaced the old one without a warning.
	if strings.Contains(st.Hosts[0].Detail, "no longer granted") || strings.Contains(st.Detail, "no longer granted") {
		t.Fatalf("a lost alias is reported: %q, %q", st.Hosts[0].Detail, st.Detail)
	}
	wantHosts := []string{name + "-0123456789abcdef0123456789abcdef01234567.relay.example", name + ".relay.example"}
	if got := n.PortalHosts("blog"); !slices.Equal(got, wantHosts) {
		t.Fatalf("PortalHosts = %q, want %q", got, wantHosts)
	}
}

// C10 (rule 20): the hint of a hostname conflict names portal.name_suffix as a second fix only while the key is off.
func TestConflictHintNamesTheNameSuffix(t *testing.T) {
	const withKey = "another Portal user owns this name on that relay; rename the flat, or turn on portal.name_suffix"
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("name_suffix=%t", on), func(t *testing.T) {
			pinSuffix(t, "hint0001")
			n, ff := newTestNet(t, Config{Relays: []string{"https://s-h.day"}, Discovery: true, NameSuffix: on})
			registered(t, n, ff, "blog")
			conflict := sdk.RelayStatus{RelayURL: "https://other.example", State: sdk.RelayFailed, Failure: sdk.RelayFailureTerminal,
				Err: fmt.Errorf("register: %w", &types.APIRequestError{StatusCode: 409, Code: types.APIErrorCodeHostnameConflict, Message: "taken"})}
			ff.last(t).set(ready("https://s-h.day", "https://blog.s-h.day"), conflict)
			waitFor(t, func() bool { return strings.Contains(n.Status().Detail, ConflictHint) })
			st := n.Status()
			want := ConflictHint
			if !on {
				want = withKey
			}
			if !strings.HasSuffix(st.Detail, "hostname conflict for blog: "+want) {
				t.Fatalf("net detail = %q, want the hint %q", st.Detail, want)
			}
			if hi := st.Hosts[0]; !strings.Contains(hi.Detail, "other.example: hostname conflict: "+want) ||
				strings.Contains(hi.Detail, "portal.name_suffix") == on {
				t.Fatalf("host detail = %q, want the hint %q", hi.Detail, want)
			}
		})
	}
}
