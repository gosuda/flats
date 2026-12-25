package scoreboard

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// fixtureFiles is a small repository whose scoreboard is complete. Tests copy
// it and break one thing.
func fixtureFiles() map[string]string {
	files := map[string]string{
		"go.mod":                                     "module example.test/app\n",
		"cmd/flats/main.go":                          "package main\n\nimport _ \"example.test/app/internal/notes\"\n\nfunc main() {}\n",
		"internal/notes/notes.go":                    "package notes\n\nimport _ \"embed\"\n\n//go:embed web/*.js\nvar web string\n",
		"internal/notes/sync.go":                     "package notes\n",
		"internal/notes/web/app.js":                  "export const app = 1;\n",
		"internal/notes/notes_test.go":               "package notes\n\nimport \"testing\"\n\nfunc TestNotes(t *testing.T) {}\nfunc TestWeb(t *testing.T) {}\nfunc helper() {}\n",
		"internal/notes/web/testdata/app.test.mjs":   "test('opens a note', () => {});\ntest('it\\'s \"kept\"', () => {});\n",
		"internal/notes/web/testdata/skips.test.mjs": "test('opens', { skip: true }, () => {});\n",
		"internal/apps/docs/_web/package.json":       `{"scripts":{"test":"node --test src/*.test.js"}}`,
		"internal/apps/docs/_web/src/edit.test.js":   "test('types a letter', () => {});\n",
		"scripts/install-smoke.sh":                   "step \"fresh install\"\n",
		".github/workflows/ci.yml":                   "name: CI\njobs:\n  test:\n    steps: []\n  docs-web:\n    steps: []\n  container:\n    steps:\n      - run: scripts/install-smoke.sh dist\n",
		"docs/spec/notes.md": `# Notes

Status: partly implemented

## Behavior

1. A note opens at once.
2. A note keeps its text.
3. The keyboard alone is enough.

## Success criteria

| Criterion | Target |
| --- | --- |
| Speed | A note opens within 200 ms |

## Current state

Rule 3 is not built yet.
`,
		"docs/contract.md": `# Contract

## Files

A flat keeps its files.

- Names are lower case.
`,
		"docs/scoreboard/features/notebook.json": `{"features": [
  {
    "id": "notebook.notes", "name": "Notes", "what": "A person writes a note.",
    "paths": ["cmd/flats/main.go", "internal/notes/notes.go", "internal/notes/web/*.js"],
    "requirements": [
      {"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},
      {"id": "keyboard-alone", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "3", "starts": "The keyboard alone",
       "not_built": "Rule 3 is not built yet."},
      {"id": "opens-in-time", "page": "docs/spec/notes.md", "criterion": "Speed", "starts": "A note opens within",
       "missing": "No check measures it."}
    ],
    "speed": [
      {"id": "open-note", "action": "Open a note", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md",
       "not_measured": "The scenarios of this area are not written yet."}
    ],
    "links": [{"to": "platform.store", "kind": "calls", "file": "internal/notes/notes.go"}]
  }
]}
`,
		"docs/scoreboard/features/platform.json": `{"features": [
  {
    "id": "platform.store", "name": "Store", "what": "Flats keeps what a person wrote.",
    "paths": ["internal/notes/sync.go"],
    "requirements": [
      {"id": "keeps-text", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}], "missing": "No check restarts the host."},
      {"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}]}
    ],
    "no_speed": "Nobody waits for it by itself.", "scored_by": ["notebook.notes"],
    "links": []
  }
]}
`,
		"docs/scoreboard/unscored.json": `{"unscored": [
  {"page": "docs/contract.md", "under": "Files", "starts": "Names are lower", "reason": "A naming convention, not a feature."}
]}
`,
		"docs/scoreboard/generated.json": `{"generated": []}
`,
	}
	return files
}

func treeOf(files map[string]string) *Tree {
	return newTree(slices.Collect(maps.Keys(files)), func(name string) ([]byte, error) { return []byte(files[name]), nil })
}

// edit replaces a text that has to be in the file once.
func edit(t *testing.T, files map[string]string, name, old, with string) {
	t.Helper()
	if n := strings.Count(files[name], old); n != 1 {
		t.Fatalf("%q occurs %d times in %s", old, n, name)
	}
	files[name] = strings.Replace(files[name], old, with, 1)
}
