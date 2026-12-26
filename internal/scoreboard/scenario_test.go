package scoreboard

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/doccheck"
)

// binary builds the Flats that the scenarios of a test drive. It uses the flags
// of go test, whose packages are compiled already. The ones of a release would
// compile everything again, so a fault that only a build without cgo has shows
// first in a measurement.
func binary(t *testing.T, root string) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	name := filepath.Join(t.TempDir(), "flats")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", name, "./cmd/flats")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return name
}

// A change of the API that breaks a scenario fails here, not in the next
// measurement. The second run finds what the first one left behind, such as an
// open preview. Nothing judges the times. The hosts run one after the other, so
// that they do not slow the tests of other packages.
func TestScenariosRun(t *testing.T) {
	unix(t)
	tree := repository(t)
	root, err := doccheck.RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	board, findings, err := load(tree)
	if err != nil || len(findings) > 0 {
		t.Fatal(err, findings)
	}
	flats := binary(t, root)
	for scenario, actions := range scenarios(board) {
		t.Run(strings.TrimPrefix(scenario, scenarioDir), func(t *testing.T) {
			dir, err := tempDir()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			h, err := newHost(flats, dir)
			if err != nil {
				t.Fatal(err)
			}
			s, err := openSide(t.Context(), h, root, filepath.Join(root, scenario), false)
			defer func() {
				if err := s.close(); err != nil {
					t.Error(err)
				}
			}()
			if err != nil {
				t.Fatal(err)
			}
			var times map[string][]float64
			for range 2 {
				if times, err = s.run(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if got := slices.Sorted(maps.Keys(times)); !slices.Equal(got, actions) {
				t.Errorf("times of %q, want those of %q", got, actions)
			}
			for name, samples := range times {
				t.Logf("%s: median %.2f ms, p95 %.2f ms of %d", name, statistic("median", samples), statistic("p95", samples), len(samples))
			}
		})
	}
}
