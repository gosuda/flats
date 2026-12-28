package portal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/portal-tunnel/v2/portal/identity"
	"github.com/gosuda/portal-tunnel/v2/portal/namespace"
	"github.com/gosuda/portal-tunnel/v2/sdk"
	"github.com/gosuda/portal-tunnel/v2/types"
	"github.com/gosuda/portal-tunnel/v2/utils"

	"github.com/gosuda/flats/internal/core"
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

func storedIdentity(t *testing.T, dir, slug string) types.Identity {
	t.Helper()
	id, err := identity.Parse([]byte(readFile(t, filepath.Join(dir, slug+".json"))))
	if err != nil {
		t.Fatal(err)
	}
	return id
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
			if got, err := namespace.NormalizeServiceName(name); err != nil || got != name {
				t.Fatalf("NormalizeServiceName(%q) = %q, %v", name, got, err)
			}
			if got := storedIdentity(t, dir, slug).Name; got != "" {
				t.Fatalf("the identity file holds the service name %q, want none", got)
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
	// A new registration on the same backend must reread the edited file.
	if err := n.Stop("blog"); err != nil {
		t.Fatal(err)
	}
	const padded = " \tz9z9z9z9\r\n"
	writeFile(t, path, padded)
	if name := registered(t, n, ff, "blog"); name != "blog-z9z9z9z9" {
		t.Fatalf("after the edit the same backend registered %q", name)
	}
	if got := readFile(t, path); got != padded {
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
// file keeps the service name it stored (empty for a new SDK v2.8 file), and a served route keeps the name it registered.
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
		if got := storedIdentity(t, dir, "blog").Name; got != "" {
			t.Fatalf("after %s the identity file holds the service name %q, want none", after, got)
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

// C8 (rules 17 and 25): saving a token secret preserves a legacy name even when
// it differs from the slug. Test credentials exercise the gate on a fixed fake
// alias and lease epoch. The host cannot issue a link for that alias.
func TestNameSuffixWithSignIn(t *testing.T) {
	dir := t.TempDir()
	old := writeIdentityWithoutSecret(t, dir, "app", "legacy")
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
			t.Fatalf("after %s the identity file lost its token secret or changed its address", after)
		}
		got := storedIdentity(t, dir, "app")
		if got.Name != old.Name || got.PrivateKey != old.PrivateKey {
			t.Fatalf("after %s the identity file changed its name or signing key", after)
		}
	}
	stored("the first open")
	link, err := n.IssuePortalCredential(t.Context(), "app", "guest", time.Now().Add(time.Hour))
	if !errors.Is(err, core.ErrNoCanonicalHost) || link != (core.PortalCredential{}) {
		t.Fatalf("IssuePortalCredential = %v, want ErrNoCanonicalHost and no link", err)
	}
	signInWith(t, n, v, "guest")
	wantFlat(t, v, "/", "flat /")

	// The new gate accepts the session while the registered name and alias epoch stay the same.
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	noDraw(t)
	n, ff = suffixNet(t, dir, true)
	v2, _ := serveGated(t, n, ff, flat.handler("restarted"), credentialGate(1, "guest"))
	v2.Cookies = v.Cookies
	wantFlat(t, v2, "/", "restarted /")

	// Renewal ends the session. A fresh test credential works.
	if _, renewed, err := n.RenewPortalIdentity(t.Context(), "app"); err != nil || !renewed {
		t.Fatalf("RenewPortalIdentity = %v, %v", renewed, err)
	}
	stored("the renewal")
	if got := n.entry("app").id.Name; got != id.Name {
		t.Fatalf("renewal changed the registration from %q to %q", id.Name, got)
	}
	wantLogin(t, v2, "/")
	signInWith(t, n, v2, "guest")
	wantFlat(t, v2, "/", "restarted /")

	// A start with the key off registers the slug: the session of the name with the suffix is refused.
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

// C8 (rule 17): compare the JSON field before the SDK normalizes its value.
func TestNameSuffixKeepsStoredNameOnRenewal(t *testing.T) {
	for _, tc := range []struct{ label, name string }{
		{"legacy", `" Journal "`},
		{"empty", `""`},
		{"absent", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			dir := t.TempDir()
			old := writeIdentityWithoutSecret(t, dir, "app", "")
			path := filepath.Join(dir, "app.json")
			fields := func() map[string]json.RawMessage {
				t.Helper()
				var m map[string]json.RawMessage
				if err := json.Unmarshal([]byte(readFile(t, path)), &m); err != nil {
					t.Fatal(err)
				}
				return m
			}
			if tc.name != "" {
				m := fields()
				m["name"] = json.RawMessage(tc.name)
				b, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, path, string(b))
			}
			pinSuffix(t, "gate0001")
			n, ff := suffixNet(t, dir, true)
			var previous string
			check := func(after string, serving bool) {
				t.Helper()
				if got := string(fields()["name"]); got != tc.name {
					t.Errorf("after %s the stored name is %q, want %q", after, got, tc.name)
				}
				if storedIdentity(t, dir, "app").PrivateKey != old.PrivateKey {
					t.Errorf("after %s the signing key changed", after)
				}
				_, secret := storedTokenSecret(t, path)
				if secret == "" || secret == previous {
					t.Errorf("after %s the file lacks a fresh token secret", after)
				}
				previous = secret
				if serving {
					id := n.entry("app").id
					if id.Name != "app-gate0001" || id.PrivateKey != old.PrivateKey || id.TokenSecret != secret {
						t.Errorf("after %s the route lost its registered name, key or current token secret", after)
					}
				}
			}
			var flat flatRecorder
			serveGated(t, n, ff, flat.handler("flat"), credentialGate(1, "guest"))
			check("the first save", true)
			if _, renewed, err := n.RenewPortalIdentity(t.Context(), "app"); err != nil || !renewed {
				t.Fatalf("RenewPortalIdentity = %v, %v", renewed, err)
			}
			check("online renewal", true)
			if err := n.Stop("app"); err != nil {
				t.Fatal(err)
			}
			if _, renewed, err := RenewTokenSecretFile(dir, "app"); err != nil || !renewed {
				t.Fatalf("RenewTokenSecretFile = %v, %v", renewed, err)
			}
			check("offline renewal", false)
		})
	}
}

// C5 and C12 (rules 6 and 15): a backend with the key off registers the slug and leaves the file alone, so the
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

// C12 (rules 6 and 15): the default ignores an invalid suffix and creates no file.
func TestNameSuffixOffByDefault(t *testing.T) {
	dir := t.TempDir()
	noDraw(t)
	n, ff := newTestNet(t, Config{Dir: dir, Discovery: true})
	if name := registered(t, n, ff, "blog"); name != "blog" {
		t.Fatalf("registered %q", name)
	}
	// An invalid suffix cannot prevent registration while the key is off.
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
			if tc.name != "a write that fails" && !strings.Contains(err.Error(), "delete it to draw a new suffix") {
				t.Fatalf("missing recovery instructions: %v", err)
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

// C6 (rule 12): a missing symlink target does not mean the suffix path is free.
func TestNameSuffixKeepsDanglingLink(t *testing.T) {
	dir := t.TempDir()
	path := suffixFile(dir, "blog")
	target := filepath.Join(dir, "missing")
	if err := ostest.Symlink(t, target, path); err != nil {
		t.Fatal(err)
	}
	draws := pinSuffix(t, "never001")
	n, ff := suffixNet(t, dir, true)
	_, err := n.Serve(t.Context(), "blog", hello("x"), false)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "delete it to draw a new suffix") {
		t.Errorf("Serve = %v, want the path and recovery instructions", err)
	}
	if *draws != 0 || ff.count() != 0 || n.entry("blog") != nil {
		t.Errorf("the refused open made %d draws and %d exposures", *draws, ff.count())
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Errorf("Readlink = %q, %v, want the original link to %q", got, err, target)
	}
}

// writeIdentityNamed writes the identity file of slug with name as the name of the identity, as an operator who edits
// the file can.
func writeIdentityNamed(t *testing.T, dir, slug, name string) types.Identity {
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
	return id
}

// C7 (rules 6–8, 10 and 11): a stored name never overrides the slug.
func TestNameSuffixBaseName(t *testing.T) {
	long := "a" + strings.Repeat("b", 54)
	for _, stored := range []string{"", "blog", "journal", long} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("stored=%q/on=%t", stored, on), func(t *testing.T) {
				dir := t.TempDir()
				id := writeIdentityNamed(t, dir, "blog", stored)
				path := filepath.Join(dir, "blog.json")
				before := readFile(t, path)
				pinSuffix(t, "base0001")
				n, ff := suffixNet(t, dir, on)
				want := "blog"
				if on {
					want += "-base0001"
				}
				if got := registered(t, n, ff, "blog"); got != want {
					t.Fatalf("registered %q, want %q", got, want)
				}
				if ff.last(t).id.PrivateKey != id.PrivateKey || readFile(t, path) != before {
					t.Fatal("opening the route changed its signing identity or the identity file")
				}
				if on && readFile(t, suffixFile(dir, "blog")) != "base0001\n" {
					t.Fatal("the suffix was not stored under the slug")
				}
			})
		}
	}

	t.Run("equal suffixes on different slugs", func(t *testing.T) {
		pinSuffix(t, "base0001")
		n, ff := suffixNet(t, t.TempDir(), true)
		for _, slug := range []string{"blog", "docs"} {
			if got := registered(t, n, ff, slug); got != slug+"-base0001" {
				t.Fatalf("registered %q for %q", got, slug)
			}
		}
	})

	t.Run("a route longer than a valid slug", func(t *testing.T) {
		pinSuffix(t, "long0001")
		n, ff := suffixNet(t, t.TempDir(), true)
		name := long + "-long0001"
		_, reason := namespace.NormalizeServiceName(name)
		_, err := n.Serve(t.Context(), long, hello("x"), false)
		if reason == nil || err == nil || !strings.Contains(err.Error(), name) ||
			!strings.Contains(err.Error(), "portal.name_suffix") || !strings.Contains(err.Error(), reason.Error()) {
			t.Fatalf("Serve = %v, want the registration name, key and SDK error %v", err, reason)
		}
		if ff.count() != 0 || n.entry(long) != nil {
			t.Fatalf("the refused open made %d exposures", ff.count())
		}
	})
}

// C9 (rules 18 and 19): the test supplies a relay status for the name the
// backend registered. Only the optional C11 check uses a public relay.
func TestNameSuffixShowsTheReportedHost(t *testing.T) {
	dir := t.TempDir()
	pinSuffix(t, "show0001")
	n, ff := newTestNet(t, Config{Dir: dir, Relays: []string{"https://relay.example"}, NameSuffix: true})
	name := registered(t, n, ff, "blog")
	if name != "blog-show0001" {
		t.Fatalf("registered %q", name)
	}
	if got := ff.last(t).metadata()[0].Description; got != "Flats: blog" {
		t.Fatalf("relay description = %q", got)
	}
	alias := "https://" + name + ".relay.example"
	ff.last(t).set(sdk.RelayStatus{RelayURL: "https://relay.example", PublicURL: alias, AliasURL: alias, State: sdk.RelayReady})

	waitFor(t, func() bool { return n.URL("blog") == alias })
	if got := n.URLs("blog"); !slices.Equal(got, []string{alias}) {
		t.Fatalf("URLs = %v", got)
	}
	st := n.Status()
	if len(st.Hosts) != 1 || st.Hosts[0].Host != "blog" || st.Hosts[0].URL != alias || st.Hosts[0].State != "ready" {
		t.Fatalf("status hosts = %+v", st.Hosts)
	}
	wantHosts := []string{name + ".relay.example"}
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
