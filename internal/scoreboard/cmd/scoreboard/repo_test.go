package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	rowsFile = "docs/scoreboard/features/notebook.json"
	rows     = `{"features": [{"id": "notebook.notes", "name": "Notes", "what": "A person writes a note.", "paths": ["cmd/flats/main.go"],
  "requirements": [{"id": "opens", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
    "checks": [{"go": "./cmd/flats", "tests": ["TestNotes"]}]}],
  "no_speed": "Nobody waits.", "links": []}]}
`
	jobs = `{"container": {"result": "success"}, "docs-web": {"result": "success"}, "install-macos": {"result": "success"}, "netbird": {"result": "success"},
"notebook-memory": {"result": "skipped"}, "sheet-browser": {"result": "success"}, "test": {"result": "success"}, "windows": {"result": "success"}}`
	result = `{"package":"example.test/app/cmd/flats","test":"TestNotes","result":"pass"}`
)

// workTree is a small repository with rows, in a directory of its own.
type workTree struct {
	t    *testing.T
	root string
}

func newWorkTree(t *testing.T) *workTree {
	t.Helper()
	w := &workTree{t, t.TempDir()}
	w.git("init", "-q", "-b", "main")
	for name, text := range map[string]string{
		"go.mod":                               "module example.test/app\n",
		"cmd/flats/main.go":                    "package main\n\nfunc main() {}\n",
		"cmd/flats/main_test.go":               "package main\n\nimport \"testing\"\n\nfunc TestNotes(t *testing.T) {}\n",
		"internal/apps/docs/_web/package.json": `{"scripts": {"test": "node --test src/*.test.js"}}`,
		".github/workflows/ci.yml":             "jobs:\n  test:\n    steps: []\n",
		"docs/spec/notes.md":                   "# Notes\n\nStatus: implemented\n\n## Behavior\n\n1. A note opens at once.\n",
		"docs/scoreboard/unscored.json":        `{"unscored": []}`,
		"docs/scoreboard/generated.json":       `{"generated": []}`,
		rowsFile:                               rows,
	} {
		w.write(name, text)
	}
	w.git("add", "-A")
	if out, code := w.run("generate"); code != 0 {
		t.Fatalf("generate: exit %d:\n%s", code, out)
	}
	w.commit()
	return w
}

func (w *workTree) write(name, text string) {
	w.t.Helper()
	name = filepath.Join(w.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *workTree) git(args ...string) {
	w.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", w.root, "-c", "user.name=test", "-c", "user.email=test@example.test", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		w.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func (w *workTree) commit() {
	w.t.Helper()
	w.git("add", "-A")
	w.git("commit", "-q", "-m", "files")
}

// run calls the command as main does.
func (w *workTree) run(args ...string) (output string, code int) {
	w.t.Helper()
	var out strings.Builder
	code = run(w.t.Context(), append([]string{"-root", w.root}, args...), strings.NewReader(""), &out, &out)
	return out.String(), code
}

func (w *workTree) expect(want int, text string, args ...string) string {
	w.t.Helper()
	out, code := w.run(args...)
	if code != want || !strings.Contains(out, text) {
		w.t.Errorf("scoreboard %s: exit %d, want %d and %q:\n%s", strings.Join(args, " "), code, want, text, out)
	}
	return out
}

// TestExitCodeOfAVerdict covers the statuses that the workflows rely on: 1 for
// findings and 2 for an error.
func TestExitCodeOfAVerdict(t *testing.T) {
	w := newWorkTree(t)
	w.expect(0, "PASS ", "check")

	results := t.TempDir()
	record := func(name, text string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(results, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(results, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	record("jobs.json", jobs)
	record("scoreboard.test.other/go.jsonl", result)
	w.expect(0, "PASS ", "evidence", "-lanes", "pr", results)
	record("scoreboard.test.other/go.jsonl", strings.Replace(result, `"pass"`, `"fail"`, 1))
	w.expect(1, "25.3 ", "evidence", "-lanes", "pr", results)

	// A pull request that loses a proof.
	w.git("checkout", "-q", "-b", "pr")
	w.write(rowsFile, strings.Replace(rows, `["TestNotes"]}]`, `["TestNotes"]}], "missing": "A part."`, 1))
	w.expect(1, "25.2 ", "check") // the pages are stale
	w.expect(0, "Wrote ", "generate")
	w.expect(0, "PASS ", "check")
	w.commit()
	w.git("checkout", "-q", "main")
	w.git("merge", "-q", "--no-ff", "-m", "merge", "pr")
	gate := []string{"gate", "-main", "HEAD^1", "-head", "HEAD^2"}
	report := w.expect(1, "25.4 ", gate...)

	code := regexp.MustCompile(`(?m)^/scoreboard accept (\S+)$`).FindStringSubmatch(report)
	if code == nil {
		t.Fatalf("the report has no code:\n%s", report)
	}
	accepted := filepath.Join(t.TempDir(), "accepted")
	for text, want := range map[string]int{code[1] + "\n": 0, "# Nothing could be read.\n": 1} {
		if err := os.WriteFile(accepted, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		w.expect(want, "", append(gate, "-accepted", accepted)...)
	}
	w.expect(2, "none", append(gate, "-accepted", filepath.Join(t.TempDir(), "none"))...)
}
