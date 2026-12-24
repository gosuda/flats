package scoreboard

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	notesJS    = "scripts/scoreboard/notebook/open.mjs"
	bundle     = "internal/notes/web/dist/bundle.js"
	bundleHash = "internal/notes/web/dist/INPUTS.sha256"
	lockFile   = "internal/notes/web/package-lock.json"
	generated  = "docs/scoreboard/generated.json"
	specPage   = "docs/spec/notes.md"
	contract   = "docs/contract.md"
)

// gateFiles is the repository on main: the fixture with a measured action, a
// generated bundle, and a feature for each part of it.
func gateFiles(t *testing.T) map[string]string {
	t.Helper()
	files := fixtureFiles()
	edit(t, files, "internal/notes/notes.go", "web/*.js", "web/*.js web/dist")
	maps.Copy(files, map[string]string{
		bundle:                                 "bundle 1\n",
		bundleHash:                             "hash 1\n",
		lockFile:                               "{}\n",
		"internal/notes/web/src/edit.js":       "edit\n",
		"internal/notes/web/src/paint.js":      "paint\n",
		"internal/notes/web/src/paint.test.js": "test\n",
		"internal/notes/benchdata/gen.go":      "package benchdata\n",
		notesJS:                                "'use strict';\nimport '../../lib/page.mjs';\n",
		"scripts/lib/page.mjs":                 "'use strict';\n",
		generated: `{"generated": [{"files": "internal/notes/web/dist/**", "sources": ["internal/notes/web/src/**"], "pins": ["internal/notes/web/package-lock.json"],
  "records": ["internal/notes/web/dist/INPUTS.sha256"], "stands_for": ["notebook.editor"]}]}
`,
		"docs/scoreboard/results/notebook.notes.json": `{"feature": "notebook.notes", "actions": {"open-note": {"reference": {"built_on": "0123456789", "source": "", "date": "2027-01-05", "samples_ms": [[150]]}}}}
`,
	})
	edit(t, files, notesRow, `"not_measured": "The scenarios of this area are not written yet."`, `"scenario": "`+notesJS+`", "data": "internal/notes/benchdata"`)
	edit(t, files, notesRow, "\n]}\n", `,
  {"id": "notebook.editor", "name": "Editor", "what": "A person types.", "paths": ["internal/notes/web/src/edit*.js", "internal/notes/web/src/paint.test.js"],
   "requirements": [], "no_speed": "Part of opening.", "links": []},
  {"id": "notebook.paint", "name": "Painting", "what": "A person sees the text.", "paths": ["internal/notes/web/src/paint.js"],
   "requirements": [], "no_speed": "Part of opening.", "links": [{"to": "notebook.editor", "kind": "calls", "file": "internal/notes/web/src/paint.js"}]}
]}
`)
	return files
}

// repo is a temporary repository.
type repo struct {
	t    *testing.T
	root string
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.root, "-c", "user.name=test", "-c", "user.email=test@example.test", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit makes the files the whole content of the work tree, with their
// pages when there are rows, and commits it.
func (r *repo) commit(files map[string]string, stalePages ...string) {
	r.t.Helper()
	files = maps.Clone(files)
	if files[notesRow] != "" {
		pages, err := Generate(treeOf(files))
		if err != nil {
			r.t.Fatal(err)
		}
		maps.Copy(files, pages)
	}
	for _, name := range stalePages {
		files[name] = "stale\n"
	}
	for _, f := range strings.Fields(r.git("ls-files")) {
		if _, ok := files[f]; !ok {
			if err := os.Remove(filepath.Join(r.root, f)); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	writeFiles(r.t, r.root, files)
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", "files")
}

// pullRequest is a repository whose HEAD merges a pull request into main.
func pullRequest(t *testing.T, onMain map[string]string, change func(files map[string]string), stale ...string) *repo {
	t.Helper()
	r := &repo{t: t, root: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.commit(onMain)
	r.git("checkout", "-q", "-b", "pr")
	files := maps.Clone(onMain)
	change(files)
	r.commit(files, stale...)
	r.git("checkout", "-q", "main")
	r.git("merge", "-q", "--no-ff", "-m", "merge", "pr")
	return r
}

func (r *repo) gate(accepted string) *GateReport {
	r.t.Helper()
	g, err := Gate(r.root, "HEAD^1", "HEAD^2", accepted)
	if err != nil {
		r.t.Fatal(err)
	}
	return g
}

func (g *GateReport) findingLines() string {
	var out []string
	for _, f := range g.Findings {
		out = append(out, f.Rule+" "+f.String())
	}
	return strings.Join(out, "\n")
}

const secondRule = `
  {"id": "keeps-more", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`

const originalRuleMissing = `
  {"id": "opens-original", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "missing": "No check."},`

func TestGate(t *testing.T) {
	const notes = "docs/scoreboard/features/notebook.json: notebook.notes"
	const store = "docs/scoreboard/features/platform.json: platform.store"
	type edits [][3]string
	for name, c := range map[string]struct {
		edits edits
		add   map[string]string
		drop  []string
		stale []string
		want  string
	}{
		"nothing worse": {edits: edits{{"internal/notes/notes.go", "var web string", "var web, other string"}}},
		"missing owner": {
			edits: edits{{"cmd/flats/main.go", "func main", "import _ \"example.test/app/internal/extra\"\n\nfunc main"}},
			add:   map[string]string{"internal/extra/extra.go": "package extra\n"},
			want: `25.1 internal/extra/extra.go: this shipped file belongs to no feature. Add it to "paths" of its feature in docs/scoreboard/features/, or to docs/scoreboard/unscored.json with a reason. ` +
				`Files beside it belong to notebook.editor, notebook.notes, notebook.paint, platform.store`,
		},
		"missing rule": {
			edits: edits{{specPage, "3. The keyboard", "4. Two people write.\n3. The keyboard"}},
			want: `25.1 docs/spec/notes.md:9: rule 4 under "Behavior" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` +
				`{"id": "...", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "Two people write."}`,
		},
		"the same number under another heading": {
			edits: edits{{specPage, "## Success criteria", "### Sharing\n\n1. Anyone can read.\n\n## Success criteria"}},
			want: `25.1 docs/spec/notes.md:13: rule 1 under "Behavior > Sharing" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` +
				`{"id": "...", "page": "docs/spec/notes.md", "under": "Behavior > Sharing", "rule": "1", "starts": "Anyone can read."}`,
		},
		"stale page": {
			stale: []string{"docs/scoreboard/map.md"},
			want:  "25.2 docs/scoreboard/map.md: the page does not match the rows and results; run `make scoreboard`",
		},
		"a proof swapped for another": {
			edits: edits{
				{notesRow, `"starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]}`, `"starts": "A note opens",
       "missing": "No check."}`},
				{notesRow, `"requirements": [
`, `"requirements": [` + secondRule + "\n"},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and is not any more: No check. Name checks that cover the whole rule`,
		},
		"a proof id reused for another rule": {
			edits: edits{
				{notesRow, `"rule": "1", "starts": "A note opens"`, `"rule": "2", "starts": "A note keeps"`},
				{notesRow, `"requirements": [
`, `"requirements": [` + originalRuleMissing + "\n"},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and its row now names another promise. Put the original promise back with the checks that prove it`,
		},
		"a proof that left the rows": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once"`, `{"id": "opens-soon"`},
				{notesRow, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]}`, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}], "missing": "A part."}`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back with the checks that prove it`,
		},
		"a proof that moved to the unscored list": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{unscored, `{"unscored": [`, `{"unscored": [{"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "reason": "Not wanted."},`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back with the checks that prove it`,
		},
		"a gap that moved to the unscored list": {
			edits: edits{
				{notesRow, `,
      {"id": "opens-in-time", "page": "docs/spec/notes.md", "criterion": "Speed", "starts": "A note opens within",
       "missing": "No check measures it."}`, ``},
				{unscored, `{"unscored": [`, `{"unscored": [{"page": "docs/spec/notes.md", "criterion": "Speed", "starts": "A note opens", "reason": "A person judges it."},`},
			},
		},
		"a proof that moved to another feature": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`},
			},
		},
		"a rule that was removed with its proof": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{specPage, "1. A note opens at once.\n", ""},
			},
		},
		"a rule with a new number": {
			edits: edits{{specPage, "1. A note opens at once.", "7. A note opens at once."}, {notesRow, `"rule": "1"`, `"rule": "7"`}},
		},
		"a contract section that no row names any more": {
			edits: edits{
				{storeRow, `,
      {"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}]}`, ``},
				{unscored, `
  {"page": "docs/contract.md", "under": "Files", "starts": "Names are lower", "reason": "A naming convention, not a feature."}
`, ``},
			},
			want: `25.4 ` + store + `/keeps-files: was proven on main and left the rows, but docs/contract.md still states the statement "A flat keeps" under "Files". Put it back with the checks that prove it`,
		},
		"action removed": {
			edits: edits{
				{notesRow, `"speed": [
      {"id": "open-note", "action": "Open a note", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md",
       "scenario": "` + notesJS + `", "data": "internal/notes/benchdata"}
    ]`, `"no_speed": "Nobody waits."`},
				{storeRow, `, "scored_by": ["notebook.notes"]`, ``},
			},
			want: `25.6 ` + notes + `/open-note: the action was removed` + "\n" +
				`25.6 ` + store + `: "scored_by" does not name notebook.notes any more`,
		},
		"scenario removed": {
			edits: edits{{notesRow, `"scenario": "` + notesJS + `", "data": "internal/notes/benchdata"`, `"not_measured": "Too noisy."`}},
			drop:  []string{notesJS},
			want:  `25.6 ` + notes + `/open-note: the scenario was removed; the action was measured on main and is "not measured" now`,
		},
		"target raised": {
			edits: edits{{notesRow, `"target_ms": 200`, `"target_ms": 300`}},
			want:  `25.6 ` + notes + `/open-note: the target went up from 200 ms to 300 ms`,
		},
		"target lowered": {edits: edits{{notesRow, `"target_ms": 200`, `"target_ms": 100`}}},
		"statistic changed": {
			edits: edits{{notesRow, `"p95"`, `"median"`}},
			want:  `25.6 ` + notes + `/open-note: the statistic changed from p95 to median`,
		},
		"marked not measured": {
			edits: edits{{notesRow, `"data": "internal/notes/benchdata"`, `"data": "internal/notes/benchdata", "not_measured": "Too noisy."`}},
			want:  `25.6 ` + notes + `/open-note: the action was measured on main and is "not measured" now`,
		},
		"a feature taken out of scored_by": {
			edits: edits{{storeRow, `, "scored_by": ["notebook.notes"]`, ``}},
			want:  `25.6 ` + store + `: "scored_by" does not name notebook.notes any more`,
		},
		"action renamed": {
			edits: edits{{notesRow, `"id": "open-note"`, `"id": "open-page"`}},
			want: `25.6 ` + notes + `/open-note: the action was removed` + "\n" +
				`25.8 ` + notes + `/open-page: the action is new and has no times in docs/scoreboard/results/notebook.notes.json. When it cannot be measured yet, a maintainer has to accept that`,
		},
		"new action whose trial failed": {
			edits: edits{{notesRow, `"speed": [`, `"speed": [{"id": "find", "action": "Find", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md", "scenario": "` + notesJS + `", "not_measured": "The trial failed."},`}},
			want: `25.8 ` + notes + `/find: the action is new and has no times in docs/scoreboard/results/notebook.notes.json. When it cannot be measured yet, a maintainer has to accept that. ` +
				`The row says: The trial failed.`,
		},
		"new action with times": {
			edits: edits{
				{notesRow, `"speed": [`, `"speed": [{"id": "find", "action": "Find", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md", "scenario": "` + notesJS + `"},`},
				{"docs/scoreboard/results/notebook.notes.json", `"actions": {`, `"actions": {"find": {"comparison": {"content": "sha256:x", "pairs_ms": [[90, 95]]}},`},
			},
		},
		"new feature without proof": {
			edits: edits{{storeRow, "\n]}\n", `,
  {"id": "platform.sync", "name": "Sync", "what": "Two hosts agree.", "paths": ["internal/notes/sync.go"], "requirements": [], "no_speed": "Nobody waits.", "links": []}
]}
`}},
			want: `25.7 docs/scoreboard/features/platform.json: platform.sync: the feature is new and has no proven requirement. Name checks that prove at least one`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := pullRequest(t, gateFiles(t), func(files map[string]string) {
				for _, e := range c.edits {
					edit(t, files, e[0], e[1], e[2])
				}
				maps.Copy(files, c.add)
				for _, f := range c.drop {
					delete(files, f)
				}
			}, c.stale...)
			g := r.gate("")
			if got := g.findingLines(); got != c.want {
				t.Errorf("findings:\n%s\nwant:\n%s", got, c.want)
			}
			if g.Passes() != (c.want == "") {
				t.Errorf("passes = %v", g.Passes())
			}
		})
	}
}

func TestGateRenamedProofItems(t *testing.T) {
	t.Parallel()

	t.Run("a renamed criterion", func(t *testing.T) {
		base := gateFiles(t)
		edit(t, base, notesRow, `"missing": "No check measures it."`, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]`)
		r := pullRequest(t, base, func(files map[string]string) {
			edit(t, files, specPage, `| Speed |`, `| Quick |`)
			edit(t, files, notesRow, `{"id": "opens-in-time", "page": "docs/spec/notes.md", "criterion": "Speed", "starts": "A note opens within",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]}`,
				`{"id": "opens-quickly", "page": "docs/spec/notes.md", "criterion": "Quick", "starts": "A note opens within", "missing": "No check measures it."}`)
		})
		want := `25.4 docs/scoreboard/features/notebook.json: notebook.notes/opens-in-time: was proven on main and left the rows, but docs/spec/notes.md still states criterion "Speed". Put it back with the checks that prove it`
		if got := r.gate("").findingLines(); got != want {
			t.Errorf("findings:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("a renamed contract heading", func(t *testing.T) {
		r := pullRequest(t, gateFiles(t), func(files map[string]string) {
			edit(t, files, contract, `## Files`, `## Stored files`)
			edit(t, files, unscored, `"under": "Files"`, `"under": "Stored files"`)
			edit(t, files, storeRow, `{"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}]}`,
				`{"id": "keeps-files-renamed", "page": "docs/contract.md", "under": "Stored files", "starts": "A flat keeps", "missing": "No check."}`)
		})
		want := `25.4 docs/scoreboard/features/platform.json: platform.store/keeps-files: was proven on main and left the rows, but docs/contract.md still states the statement "A flat keeps" under "Files". Put it back with the checks that prove it`
		if got := r.gate("").findingLines(); got != want {
			t.Errorf("findings:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("a renamed unscored contract heading", func(t *testing.T) {
		base := gateFiles(t)
		edit(t, base, storeRow, `"checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}]`, `"missing": "No check."`)
		r := pullRequest(t, base, func(files map[string]string) {
			edit(t, files, contract, `## Files`, `## Stored files`)
			edit(t, files, unscored, `{"page": "docs/contract.md", "under": "Files", "starts": "Names are lower", "reason": "A naming convention, not a feature."}`, `{"page": "docs/contract.md", "under": "Stored files", "reason": "A contract statement, not a feature."}`)
			edit(t, files, storeRow, `,
      {"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "missing": "No check."}`, ``)
		})
		if got := r.gate("").findingLines(); got != "" {
			t.Errorf("findings:\n%s", got)
		}
	})

	t.Run("a duplicated contract statement", func(t *testing.T) {
		r := pullRequest(t, gateFiles(t), func(files map[string]string) {
			edit(t, files, contract, `## Files`, `## Stored files`)
			edit(t, files, contract, `- Names are lower case.`, "- Names are lower case.\n\n## More files\n\nA flat keeps its files.")
			edit(t, files, unscored, `"under": "Files"`, `"under": "Stored files"`)
			edit(t, files, storeRow, `{"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}]}`,
				`{"id": "keeps-files-renamed", "page": "docs/contract.md", "under": "Stored files", "starts": "A flat keeps", "missing": "No check."},
      {"id": "keeps-more-files", "page": "docs/contract.md", "under": "More files", "starts": "A flat keeps", "missing": "No check."}`)
		})
		want := `25.4 docs/scoreboard/features/platform.json: platform.store/keeps-files: was proven on main and left the rows, but docs/contract.md still states the statement "A flat keeps" under "Files". Put it back with the checks that prove it`
		if got := r.gate("").findingLines(); got != want {
			t.Errorf("findings:\n%s\nwant:\n%s", got, want)
		}
	})
}

func TestChangedFeatures(t *testing.T) {
	for name, c := range map[string]struct {
		change      map[string]string // new content; "" removes the file
		edits       [][3]string
		changed     string
		linked      string
		comparisons string
		without     string // files that need no comparison
	}{
		"a source and its generated file": {
			change:  map[string]string{"internal/notes/web/src/paint.js": "2", bundle: "2", bundleHash: "2"},
			changed: "notebook.paint", linked: "notebook.editor",
		},
		"the generated file alone": {
			change:  map[string]string{bundle: "2"},
			changed: "notebook.editor", linked: "notebook.paint",
		},
		"a lock file with the generated file": {
			change:  map[string]string{lockFile: "2", bundle: "2", bundleHash: "2"},
			changed: "notebook.editor", linked: "notebook.paint",
		},
		"a lock file with a source": {
			change:  map[string]string{lockFile: "2", "internal/notes/web/src/paint.js": "2", bundle: "2"},
			changed: "notebook.editor notebook.paint",
		},
		"a unit test with the recorded hash": {
			change: map[string]string{"internal/notes/web/src/paint.test.js": "2", bundleHash: "2"},
		},
		"a helper that scenarios share": {
			change:  map[string]string{"scripts/lib/page.mjs": "'use strict';\n2"},
			without: "scripts/lib/page.mjs",
		},
		"the scenario": {
			change:  map[string]string{notesJS: "'use strict';\n"},
			changed: "notebook.notes", linked: "platform.store", comparisons: "notebook.notes/open-note",
		},
		"the generator of reference data": {
			change:  map[string]string{"internal/notes/benchdata/gen.go": "package benchdata\n\nvar x int\n"},
			changed: "notebook.notes", linked: "platform.store", comparisons: "notebook.notes/open-note",
		},
		"a feature that is scored by another": {
			change:  map[string]string{"internal/notes/sync.go": "package notes\n\nvar synced int\n"},
			changed: "platform.store", linked: "notebook.notes", comparisons: "notebook.notes/open-note",
		},
		"a feature that is taken out of scored_by": {
			change:  map[string]string{"internal/notes/sync.go": "package notes\n\nvar synced int\n"},
			edits:   [][3]string{{storeRow, `, "scored_by": ["notebook.notes"]`, ``}},
			changed: "platform.store", linked: "notebook.notes", comparisons: "notebook.notes/open-note",
		},
		"dependencies of the module": {
			change:  map[string]string{"go.mod": "module example.test/app\n\ngo 1.27\n"},
			without: "go.mod",
		},
		"a removed file": {
			change:  map[string]string{"internal/notes/web/app.js": "", "internal/notes/web/page.js": "1"},
			edits:   [][3]string{{notesRow, `"internal/notes/web/*.js"]`, `"internal/notes/web/page.js"]`}},
			changed: "notebook.notes", linked: "platform.store", comparisons: "notebook.notes/open-note",
		},
		"a file with another owner": {
			change: map[string]string{"internal/notes/web/app.js": "2"},
			edits: [][3]string{
				{notesRow, `"internal/notes/web/*.js"]`, `"internal/notes/notes.go"]`},
				{storeRow, `"internal/notes/sync.go"]`, `"internal/notes/sync.go", "internal/notes/web/app.js"]`},
			},
			changed: "notebook.notes platform.store", comparisons: "notebook.notes/open-note",
		},
		"only pages": {
			change: map[string]string{"docs/other.md": "# Other\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := pullRequest(t, gateFiles(t), func(files map[string]string) {
				for _, e := range c.edits {
					edit(t, files, e[0], e[1], e[2])
				}
				for f, text := range c.change {
					if text == "" {
						delete(files, f)
					} else {
						files[f] = text
					}
				}
			})
			a, err := Affected(r.root, "HEAD^1")
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range []struct{ what, got, want string }{
				{"changed", strings.Join(a.Changed(), " "), c.changed},
				{"linked", strings.Join(a.Linked, " "), c.linked},
				{"comparisons", strings.Join(a.Comparisons, " "), c.comparisons},
				{"without a comparison", strings.Join(a.Without, " "), c.without},
			} {
				if x.got != x.want {
					t.Errorf("%s: %q, want %q", x.what, x.got, x.want)
				}
			}
		})
	}
}

// TestContent checks what a comparison belongs to: every shipped file and
// scenario the pull request changes, but not a recorded hash or a test.
func TestContent(t *testing.T) {
	t.Parallel()
	content := func(change map[string]string) string {
		r := pullRequest(t, gateFiles(t), func(files map[string]string) { maps.Copy(files, change) })
		a, err := Affected(r.root, "HEAD^1")
		if err != nil {
			t.Fatal(err)
		}
		return a.Content
	}
	first := content(map[string]string{bundle: "2", bundleHash: "2"})
	if !strings.HasPrefix(first, "sha256:") || len(first) != len("sha256:")+64 {
		t.Fatalf("content = %q", first)
	}
	for name, c := range map[string]struct {
		change map[string]string
		same   bool
	}{
		"another recorded hash":       {map[string]string{bundle: "2", bundleHash: "3"}, true},
		"a test and a page as well":   {map[string]string{bundle: "2", "internal/notes/web/src/paint.test.js": "9", "docs/other.md": "# Other\n"}, true},
		"another content of the file": {map[string]string{bundle: "3", bundleHash: "2"}, false},
		"a file of another feature":   {map[string]string{bundle: "2", "internal/notes/sync.go": "package notes\n\nvar x int\n"}, false},
		"a shared helper as well":     {map[string]string{bundle: "2", "scripts/lib/page.mjs": "'use strict';\n2"}, false},
		"reference data as well":      {map[string]string{bundle: "2", "internal/notes/benchdata/gen.go": "package benchdata\n\n// 2\n"}, false},
	} {
		if got := content(c.change); (got == first) != c.same {
			t.Errorf("%s: same content = %v, want %v", name, got == first, c.same)
		}
	}
}

// TestGateBeforeTheScoreboard covers a branch that is older than the rows,
// and the pull request that adds them.
func TestGateBeforeTheScoreboard(t *testing.T) {
	t.Parallel()
	bare := func(files map[string]string) map[string]string {
		files = maps.Clone(files)
		maps.DeleteFunc(files, func(name, _ string) bool { return strings.HasPrefix(name, "docs/scoreboard/") })
		return files
	}
	full := gateFiles(t)

	t.Run("the first pull request", func(t *testing.T) {
		r := pullRequest(t, bare(full), func(files map[string]string) { maps.Copy(files, full) })
		g := r.gate("")
		if got := g.findingLines(); got != "" || !g.Passes() {
			t.Errorf("findings:\n%s", got)
		}
	})

	older := func(change map[string]string) *repo {
		r := &repo{t: t, root: t.TempDir()}
		r.git("init", "-q", "-b", "main")
		r.commit(bare(full))
		r.git("checkout", "-q", "-b", "pr")
		files := bare(full)
		maps.Copy(files, change)
		r.commit(files)
		r.git("checkout", "-q", "main")
		r.commit(full)
		r.git("merge", "-q", "--no-ff", "-m", "merge", "pr")
		return r
	}
	t.Run("an older branch", func(t *testing.T) {
		r := older(map[string]string{"internal/notes/sync.go": "package notes\n\nvar x int\n"})
		g := r.gate("")
		if got := g.findingLines(); got != "" {
			t.Errorf("findings:\n%s", got)
		}
		if !strings.Contains(g.Text, "| Store (`platform.store`) |") {
			t.Errorf("the report does not name the changed feature:\n%s", g.Text)
		}
	})
	t.Run("an older branch with a new file", func(t *testing.T) {
		r := older(map[string]string{"internal/notes/web/new.js": "1", "internal/notes/late.go": "package notes\n"})
		want := `25.1 internal/notes/late.go: this shipped file belongs to no feature. Add it to "paths" of its feature in docs/scoreboard/features/, or to docs/scoreboard/unscored.json with a reason. ` +
			`Files beside it belong to notebook.notes, platform.store`
		if got := r.gate("").findingLines(); got != want {
			t.Errorf("findings:\n%s\nwant:\n%s", got, want)
		}
	})
}

var codeRE = regexp.MustCompile(`(?m)^    /scoreboard accept ([0-9a-f]{32})$`)

func codeOf(t *testing.T, g *GateReport) string {
	t.Helper()
	m := codeRE.FindStringSubmatch(g.Text)
	if m == nil {
		t.Fatalf("the report has no code:\n%s", g.Text)
	}
	return m[1]
}

func TestAcceptance(t *testing.T) {
	t.Parallel()
	raise := [3]string{notesRow, `"target_ms": 200`, `"target_ms": 300`}
	run := func(edits [][3]string, change map[string]string) *repo {
		return pullRequest(t, gateFiles(t), func(files map[string]string) {
			for _, e := range edits {
				edit(t, files, e[0], e[1], e[2])
			}
			maps.Copy(files, change)
		})
	}

	raised := run([][3]string{raise}, nil)
	code := codeOf(t, raised.gate(""))
	if g := raised.gate(code + "\n"); !g.Passes() || !strings.Contains(g.Text, "accepted") {
		t.Errorf("an accepted finding does not pass:\n%s", g.Text)
	}
	if raised.gate(strings.Repeat("0", 32) + "\n").Passes() {
		t.Error("another code is accepted")
	}

	for name, r := range map[string]*repo{
		"one more finding":                     run([][3]string{raise, {storeRow, `, "scored_by": ["notebook.notes"]`, ``}}, nil),
		"a second raise":                       run([][3]string{{notesRow, `"target_ms": 200`, `"target_ms": 400`}}, nil),
		"the action is also marked unmeasured": run([][3]string{raise, {notesRow, `"data": "internal/notes/benchdata"`, `"data": "internal/notes/benchdata", "not_measured": "Too noisy."`}}, nil),
	} {
		if g := r.gate(code + "\n"); g.Passes() {
			t.Errorf("%s: passes with the code of the first raise:\n%s", name, g.Text)
		}
	}

	// Times that are missing are accepted for the changed content only.
	find := [3]string{notesRow, `"speed": [`, `"speed": [{"id": "find", "action": "Find", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md", "not_measured": "The trial failed."},`}
	unmeasured := run([][3]string{find}, map[string]string{"internal/notes/web/app.js": "2"})
	code = codeOf(t, unmeasured.gate(""))
	if !unmeasured.gate(code).Passes() {
		t.Error("an accepted new action does not pass")
	}
	if run([][3]string{find}, map[string]string{"internal/notes/web/app.js": "3"}).gate(code).Passes() {
		t.Error("the acceptance of a new action covers another content")
	}

	// A finding that cannot be accepted keeps the check red, with a code that
	// was accepted for the others.
	both := run([][3]string{raise, {storeRow, "\n]}\n", `,
  {"id": "platform.sync", "name": "Sync", "what": "Two hosts agree.", "paths": ["internal/notes/sync.go"], "requirements": [], "no_speed": "Nobody waits.", "links": []}
]}
`}}, nil)
	g := both.gate("")
	if both.gate(codeOf(t, g)).Passes() {
		t.Errorf("a new feature without proof is accepted:\n%s", g.Text)
	}
	only := run([][3]string{{"docs/spec/notes.md", "3. The keyboard", "4. Two people write.\n3. The keyboard"}}, nil).gate("")
	if codeRE.MatchString(only.Text) {
		t.Errorf("the report offers a code for a finding that cannot be accepted:\n%s", only.Text)
	}
}

func TestGateReport(t *testing.T) {
	t.Parallel()
	r := pullRequest(t, gateFiles(t), func(files map[string]string) {
		edit(t, files, storeRow, `"missing": "No check restarts the host."`, `"missing": "No check restarts the host twice."`)
		edit(t, files, storeRow, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]`, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}, {"manual": "node scripts/e2e.mjs", "tests": ["restarts"]}]`)
		edit(t, files, notesRow, `"missing": "No check measures it."`, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]`)
		edit(t, files, notesRow, `"target_ms": 200`, `"target_ms": 300`)
		files["internal/notes/notes.go"] += "\n"
		files["scripts/lib/page.mjs"] += "\n"
		files["go.mod"] += "\n"
	})
	g := r.gate("# The comments could not be read, so nothing is accepted.\n")
	code := codeOf(t, g)
	want := `# Feature scoreboard

**Fails** with 1 finding.

> This pull request changes how it is judged. Read these changes before you trust the result: ` + "`scripts/lib/page.mjs`" + `

## Findings

- 25.6 docs/scoreboard/features/notebook.json: notebook.notes/open-note: the target went up from 200 ms to 300 ms

A person with write access can accept this. They comment the line below on the pull request and run this check again.

    /scoreboard accept ` + code + `

The comments could not be read, so nothing is accepted.

## Changed features

| Feature | Correctness | Speed | Changed files |
| --- | --- | --- | --- |
| Notes (` + "`notebook.notes`" + `) | 50% (1 of 2) → 100% (2 of 2) | 100% | ` + "`internal/notes/notes.go`" + ` |

## Linked features

| Feature | Correctness | Speed |
| --- | --- | --- |
| Store (` + "`platform.store`" + `) | 50% (1 of 2) | no speed score |

## Checks that a person starts

- ` + "`platform.store`: `node scripts/e2e.mjs`" + `: restarts

## Changed without a comparison

These files need no speed comparison of their own; the full run before the next release covers them: ` + "`go.mod`, `scripts/lib/page.mjs`" + `
`
	if g.Text != want {
		t.Errorf("report:\n%s\nwant:\n%s", g.Text, want)
	}

	quiet := pullRequest(t, gateFiles(t), func(files map[string]string) { files["docs/other.md"] = "# Other\n" }).gate("")
	if want := "# Feature scoreboard\n\n**Passes.** No feature is changed.\n"; quiet.Text != want {
		t.Errorf("report:\n%s\nwant:\n%s", quiet.Text, want)
	}
	if files := slices.Sorted(maps.Keys(gateFiles(t))); !slices.Contains(files, lockFile) {
		t.Fatal("the fixture lost its lock file")
	}
}
