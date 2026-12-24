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

// The files whose cases can be skipped unnoticed are few and known, so the
// pattern neither misses one nor bars others by mistake.
func TestNodeFilesThatSkip(t *testing.T) {
	tree := repository(t)
	var got []string
	for _, f := range tree.files {
		if !strings.HasSuffix(f, ".test.mjs") {
			continue
		}
		b, err := tree.Read(f)
		if err != nil {
			t.Fatal(err)
		}
		if nodeSkipRE.Match(b) {
			got = append(got, path.Base(f))
		}
	}
	if want := []string{"geom.test.mjs", "structure.test.mjs"}; !slices.Equal(got, want) {
		t.Errorf("files with skip, todo or only: %v, want %v", got, want)
	}
}
