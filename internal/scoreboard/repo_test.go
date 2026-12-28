package scoreboard

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/doccheck"
)

// repository returns the tree that this test runs in.
func repository(t *testing.T) *Tree {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root, err := doccheck.RepoRoot(".")
	if err != nil {
		t.Skipf("not in a Git work tree: %v", err)
	}
	tree, err := WorkTree(root)
	if err != nil {
		t.Fatal(err)
	}
	// The cache of go test sees only what the test itself opens, not what git
	// lists: with the directories, a new file makes this test run again.
	dirs := map[string]bool{}
	for _, f := range tree.files {
		if d := path.Dir(f); !dirs[d] {
			dirs[d] = true
			if _, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(d))); err != nil {
				t.Fatal(err)
			}
		}
	}
	return tree
}

// TestRepositoryScoreboard runs `scoreboard check` under go test. `make
// docs-check` runs it too.
func TestRepositoryScoreboard(t *testing.T) {
	r, err := Audit(repository(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.Findings {
		t.Errorf("%s %s", f.Rule, f)
	}
}

func TestPlatformsMatchTheReleaseScript(t *testing.T) {
	const script = "scripts/build-release.sh"
	b, err := repository(t).Read(script)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`FLATS_RELEASE_TARGETS:-([^}]+)\}`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s has no default for FLATS_RELEASE_TARGETS", script)
	}
	if got := strings.Fields(string(m[1])); !slices.Equal(got, platforms) {
		t.Errorf("%s builds %v, the scoreboard looks at %v", script, got, platforms)
	}
}

// TestWhatJudgesAPullRequest checks that the notice of rule 33 covers the code
// that the tool is built from and the actions that its workflows use.
func TestWhatJudgesAPullRequest(t *testing.T) {
	tree := repository(t)
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if and .Module .Module.Main}}{{.ImportPath}}{{end}}", "./cmd/scoreboard").Output()
	if err != nil {
		t.Fatal(err)
	}
	packages := strings.Fields(string(out))
	if len(packages) < 3 {
		t.Fatalf("the tool is built from %v", packages)
	}
	for _, p := range packages {
		dir := strings.TrimPrefix(p, "github.com/gosuda/flats/")
		for _, f := range tree.dirs[dir] {
			if !matchesAny(judging, path.Join(dir, f)) {
				t.Errorf("a change of %s/%s gives no notice", dir, f)
			}
		}
	}
	for _, workflow := range []string{ciFile, ".github/workflows/scoreboard.yml"} {
		b, err := tree.Read(workflow)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`uses: \./(\.github/actions/\S+)`).FindAllStringSubmatch(string(b), -1) {
			if name := path.Join(m[1], "action.yml"); !tree.Has(name) || !matchesAny(judging, name) {
				t.Errorf("a change of %s, which %s uses, gives no notice", name, workflow)
			}
		}
	}
}
