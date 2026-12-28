package scoreboard

import (
	"fmt"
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
	notesJS      = "scripts/scoreboard/notebook/open.mjs"
	bundle       = "internal/notes/web/dist/bundle.js"
	bundleHash   = "internal/notes/web/dist/INPUTS.sha256"
	lockFile     = "internal/notes/web/package-lock.json"
	generated    = "docs/scoreboard/generated.json"
	specPage     = "docs/spec/notes.md"
	contractPage = "docs/contract.md"
	contract     = "docs/contract.md"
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

const anotherItem = "A maintainer has to accept that, also when the item only has new words, because main had the item that it names as another one"

const secondRule = `
  {"id": "keeps-more", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`

func TestGate(t *testing.T) {
	const notes = "docs/scoreboard/features/notebook.json: notebook.notes"
	const store = "docs/scoreboard/features/platform.json: platform.store"
	const dropped = `, and its item, "A note opens at once.", is gone. If the item has new words, keep the id, with checks that prove them. If it was dropped, a maintainer has to accept that`
	const other = `, and its item, "A note opens at once.", is gone. ` + anotherItem
	const twin = `was proven on main and names an item at another place now. On main, rule %s said "A note opens at once.", too, and that place does not say it any more, so the requirement may name that item now. A maintainer has to accept that`
	const sameWords = "# Extra\n\nStatus: implemented\n\n## Behavior\n\n1. A note opens at once.\n"
	const copied = `{"id": "opens-copy", "page": "docs/spec/extra.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "missing": "No check."},`
	const twice = `{"id": "opens-twice", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`
	const again = "4. A note opens at once.\n"
	const extra = `
      {"id": "installs", "page": "docs/spec/extra.md", "under": "Behavior", "rule": "1", "starts": "Install the host", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},
      {"id": "opens-page", "page": "docs/spec/extra.md", "under": "Behavior", "rule": "2", "starts": "Open the page", "missing": "No check."},
`
	type edits [][3]string
	for name, c := range map[string]struct {
		main  edits // what main has besides the fixture
		pages map[string]string
		edits edits
		add   map[string]string
		drop  []string
		stale []string
		want  string
	}{
		"changed code without a comparison": {
			edits: edits{{"internal/notes/notes.go", "var web string", "var web, other string"}},
			want:  needsTimes,
		},
		"missing owner": {
			edits: edits{{"cmd/flats/main.go", "func main", "import _ \"example.test/app/internal/extra\"\n\nfunc main"}},
			add:   map[string]string{"internal/extra/extra.go": "package extra\n"},
			want: needsTimes + "\n" + `25.1 internal/extra/extra.go: this shipped file belongs to no feature. Add it to "paths" of its feature in docs/scoreboard/features/, or to docs/scoreboard/unscored.json with a reason. ` +
				`Files beside it belong to notebook.editor, notebook.notes, notebook.paint, platform.store`,
		},
		"missing rule": {
			edits: edits{{specPage, "3. The keyboard", "4. Two people write.\n3. The keyboard"}},
			want: `25.1 docs/spec/notes.md:9: rule 4 under "Behavior" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" +
				`{"id": "...", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "Two people write."}` + "`",
		},
		"the same number under another heading": {
			edits: edits{{specPage, "## Success criteria", "### Sharing\n\n1. Anyone can read.\n\n## Success criteria"}},
			want: `25.1 docs/spec/notes.md:13: rule 1 under "Behavior > Sharing" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" +
				`{"id": "...", "page": "docs/spec/notes.md", "under": "Behavior > Sharing", "rule": "1", "starts": "Anyone can read."}` + "`",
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
		"a proof that left the rows": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once"`, `{"id": "opens-soon"`},
				{notesRow, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]}`, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}], "missing": "A part."}`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a proof whose id names another rule": {
			edits: edits{{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",`,
				`{"id": "opens-soon", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "missing": "No check."},
      {"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps",`}},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a proof under a new number": {
			edits: edits{
				{specPage, "1. A note opens at once.", "7. A note opens at once."},
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1",`, `{"id": "opens-soon", "missing": "No check.", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "7",`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 7 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a proof under a new number, beside a new proof that begins alike": {
			edits: edits{
				{specPage, "1. A note opens at once.", "1. A note opens in a tab.\n7. A note opens at once."},
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1",`, `{"id": "opens-soon", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "7", "starts": "A note opens at", "missing": "No check."},
      {"id": "opens-in-tab", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1",`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 7 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a proof whose rule is indented": {
			edits: edits{
				{specPage, "1. A note opens at once.", " 1. A note opens at once."},
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it` + "\n" +
				`25.1 docs/spec/notes.md:7: rule 1 under "Behavior" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" +
				`{"id": "...", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens at once."}` + "`",
		},
		"a proof under a new heading": {
			edits: edits{
				{contractPage, "## Files", "## Storage"},
				{unscored, `"under": "Files"`, `"under": "Storage"`},
				{storeRow, `{"id": "keeps-files", "page": "docs/contract.md", "under": "Files",`, `{"id": "stores-files", "missing": "No check.", "page": "docs/contract.md", "under": "Storage",`},
			},
			want: `25.4 ` + store + `/keeps-files: was proven on main and left the rows, but docs/contract.md still states the statement "A flat keeps its files." under "Storage". Put it back under its id, with the checks that prove it`,
		},
		"a heading that changed with its rows": {
			edits: edits{
				{contractPage, "## Files", "## Storage"},
				{unscored, `"under": "Files"`, `"under": "Storage"`},
				{storeRow, `"page": "docs/contract.md", "under": "Files",`, `"page": "docs/contract.md", "under": "Storage",`},
			},
		},
		"a gap whose section is renamed and unscored": {
			main: edits{{storeRow, `"checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}]`, `"missing": "No check."`}},
			edits: edits{
				{contractPage, "## Files", "## Stored files"},
				{unscored, `{"page": "docs/contract.md", "under": "Files", "starts": "Names are lower", "reason": "A naming convention, not a feature."}`, `{"page": "docs/contract.md", "under": "Stored files", "reason": "A contract statement, not a feature."}`},
				{storeRow, `,
      {"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "missing": "No check."}`, ``},
			},
		},
		"a proof whose statement now stands twice": {
			edits: edits{
				{contractPage, "## Files", "## Stored files"},
				{contractPage, "- Names are lower case.", "- Names are lower case.\n\n## More files\n\nA flat keeps its files."},
				{unscored, `"under": "Files"`, `"under": "Stored files"`},
				{storeRow, `{"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",`, `{"id": "stores-files", "page": "docs/contract.md", "under": "Stored files", "starts": "A flat keeps", "missing": "No check."},
      {"id": "stores-more-files", "page": "docs/contract.md", "under": "More files", "starts": "A flat keeps", "missing": "No check.",`},
			},
			want: `25.4 ` + store + `/keeps-files: was proven on main and left the rows, but docs/contract.md still states the statement "A flat keeps its files." under "More files". Put it back under its id, with the checks that prove it`,
		},
		"a longer quote, because another statement begins alike": {
			edits: edits{
				{contractPage, "- Names are lower case.", "- Names are lower case.\n- A flat keeps its name."},
				{storeRow, `"starts": "A flat keeps",`, `"starts": "A flat keeps its files",`},
				{storeRow, `{"id": "keeps-files",`, `{"id": "keeps-name", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps its name", "missing": "No check."},
      {"id": "keeps-files",`},
			},
		},
		"a proof on a renamed page": {
			add:  map[string]string{"docs/storage.md": fixtureFiles()[contractPage]},
			drop: []string{contractPage},
			edits: edits{
				{unscored, `"docs/contract.md"`, `"docs/storage.md"`},
				{storeRow, `{"id": "keeps-files", "page": "docs/contract.md",`, `{"id": "stores-files", "missing": "No check.", "page": "docs/storage.md",`},
			},
			want: `25.4 ` + store + `/keeps-files: was proven on main and left the rows, but docs/storage.md still states the statement "A flat keeps its files." under "Files". Put it back under its id, with the checks that prove it`,
		},
		"a proof of a renamed criterion": {
			main: edits{{notesRow, `"missing": "No check measures it."`, `"checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]`}},
			edits: edits{
				{specPage, "| Speed |", "| Pace |"},
				{notesRow, `{"id": "opens-in-time", "page": "docs/spec/notes.md", "criterion": "Speed",`, `{"id": "opens-fast", "missing": "No check.", "page": "docs/spec/notes.md", "criterion": "Pace",`},
			},
			want: `25.4 ` + notes + `/opens-in-time: was proven on main and left the rows, but docs/spec/notes.md still states criterion "Pace". Put it back under its id, with the checks that prove it`,
		},
		"a page that is planned again": {
			edits: edits{
				{specPage, "Status: partly implemented", "Status: planned"},
				{unscored, `{"unscored": [`, `{"unscored": [{"page": "docs/spec/notes.md", "reason": "Planned."},`},
				{notesRow, `
      {"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},
      {"id": "keyboard-alone", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "3", "starts": "The keyboard alone",
       "not_built": "Rule 3 is not built yet."},
      {"id": "opens-in-time", "page": "docs/spec/notes.md", "criterion": "Speed", "starts": "A note opens within",
       "missing": "No check measures it."}
`, ""},
				{storeRow, `
      {"id": "keeps-text", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}], "missing": "No check restarts the host."},`, ""},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a proof that moved to the unscored list": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{unscored, `{"unscored": [`, `{"unscored": [{"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "reason": "Not wanted."},`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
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
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows` + dropped,
		},
		"a proof that another feature had on main already": {
			main: edits{{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`}},
			edits: edits{{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``}},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"new ids for two proofs of one rule": {
			main: edits{{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-too", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`}},
			edits: edits{
				{notesRow, `"id": "opens-at-once"`, `"id": "opens-soon"`},
				{storeRow, `"id": "opens-too"`, `"id": "opens-now"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it` + "\n" +
				`25.4 ` + store + `/opens-too: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"two proofs with one id that moved to a third feature": {
			main: edits{{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`}},
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{storeRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{notesRow, `"requirements": [], "no_speed": "Part of opening.", "links": []}`, `"requirements": [{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]}], "no_speed": "Part of opening.", "links": []}`},
			},
			want: `25.4 ` + store + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a proof that moved to another feature as a gap": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "missing": "No check."},`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and is not any more: No check. Name checks that cover the whole rule`,
		},
		"a dropped rule whose id another feature uses for a new rule": {
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{specPage, "1. A note opens at once.\n", ""},
				{specPage, "3. The keyboard", "4. Two people write.\n3. The keyboard"},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "Two people write", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows` + dropped,
		},
		"a dropped rule whose id names a rule that gets new words": {
			edits: edits{
				{specPage, "1. A note opens at once.\n2. A note keeps its text.", "2. A note always keeps its text."},
				{notesRow, `"rule": "1", "starts": "A note opens"`, `"rule": "2", "starts": "A note always"`},
				{storeRow, `"starts": "A note keeps"`, `"starts": "A note always"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now` + other,
		},
		"a dropped rule whose number and id go to the next rule, with new words": {
			edits: edits{
				{specPage, "1. A note opens at once.\n2. A note keeps its text.", "1. Every note keeps its text."},
				{notesRow, `"rule": "1", "starts": "A note opens"`, `"rule": "1", "starts": "Every note keeps"`},
				{storeRow, `"rule": "2", "starts": "A note keeps"`, `"rule": "1", "starts": "Every note keeps"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now` + other,
		},
		"a dropped rule whose number goes to one that begins alike": {
			main: edits{
				{specPage, "3. The keyboard", "4. A note opens twice.\n3. The keyboard"},
				{notesRow, "\"requirements\": [\n", "\"requirements\": [\n" + twice},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{specPage, "4. A note opens twice.", "1. A note opens twice."},
				{notesRow, `"rule": "4"`, `"rule": "1"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now` + other,
		},
		"two proven rules that become one, with both ids": {
			main: edits{
				{specPage, "3. The keyboard", "4. A note opens twice.\n3. The keyboard"},
				{notesRow, "\"requirements\": [\n", "\"requirements\": [\n" + twice},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n", "1. A note opens at once and twice.\n"},
				{specPage, "4. A note opens twice.\n", ""},
				{notesRow, `"rule": "4"`, `"rule": "1"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now` + other + "\n" +
				`25.4 ` + notes + `/opens-twice: was proven on main and names another item now` + strings.Replace(other, "at once", "twice", 1),
		},
		"a dropped rule whose id names a criterion that gets new words": {
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{specPage, "A note opens within 200 ms", "A note opens within 300 ms"},
				{notesRow, `,
      {"id": "opens-in-time", "page": "docs/spec/notes.md", "criterion": "Speed", "starts": "A note opens within",
       "missing": "No check measures it."}`, ``},
				{notesRow, `"under": "Behavior", "rule": "1", "starts": "A note opens"`, `"criterion": "Speed", "starts": "A note opens within"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now` + other,
		},
		"a dropped rule whose id names an old rule of an unscored page": {
			pages: map[string]string{"docs/spec/extra.md": "# Extra\n\nStatus: implemented\n\n## Behavior\n\n1. Install the host.\n"},
			main:  edits{{unscored, `{"unscored": [`, `{"unscored": [{"page": "docs/spec/extra.md", "reason": "Later."},`}},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{unscored, `{"page": "docs/spec/extra.md", "reason": "Later."},`, ``},
				{"docs/spec/extra.md", "1. Install", "9. Install"},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "9", "starts": "Install the host"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now` + other,
		},
		"two rules with new words behind a new rule": {
			edits: edits{
				{specPage, "1. A note opens at once.\n2. A note keeps its text.\n3. The keyboard", "1. A note has a title.\n2. Every note opens at once.\n4. Every note keeps its text.\n3. The keyboard"},
				{notesRow, `"rule": "1", "starts": "A note opens"`, `"rule": "2", "starts": "Every note opens"`},
				{notesRow, `"requirements": [` + "\n", `"requirements": [{"id": "has-title", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note has", "missing": "No check."},` + "\n"},
				{storeRow, `"rule": "2", "starts": "A note keeps"`, `"rule": "4", "starts": "Every note keeps"`},
			},
		},
		"a rule with new words behind a new rule, before one that is not scored": {
			main: edits{
				{storeRow, `
      {"id": "keeps-text", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}], "missing": "No check restarts the host."},`, ``},
				{unscored, `{"unscored": [`, `{"unscored": [{"page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps", "reason": "Not wanted."},`},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n2. A note keeps its text.\n3. The keyboard", "1. A note has a title.\n2. Every note opens at once.\n4. A note keeps its text.\n3. The keyboard"},
				{notesRow, `"rule": "1", "starts": "A note opens"`, `"rule": "2", "starts": "Every note opens"`},
				{notesRow, `"requirements": [` + "\n", `"requirements": [{"id": "has-title", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note has", "missing": "No check."},` + "\n"},
				{unscored, `"rule": "2"`, `"rule": "4"`},
			},
		},
		"new words that the row does not quote": {
			edits: edits{{specPage, "1. A note opens at once.", "1. Every note opens at once."}},
			want:  `25.1 ` + notes + `/opens-at-once: rule 1 under "Behavior" of docs/spec/notes.md does not start with "A note opens". It says "Every note opens at once."`,
		},
		"new words for one of two rules that say the same": {
			main: edits{
				{specPage, "3. The keyboard", again + "3. The keyboard"},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-again", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`},
			},
			edits: edits{{specPage, "1. A note opens at once.", "1. A note opens at once, on every screen."}},
		},
		"one of two rules that say the same is dropped": {
			main: edits{
				{specPage, "3. The keyboard", again + "3. The keyboard"},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-again", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows` + dropped,
		},
		"one of two rules that say the same moves": {
			main: edits{
				{specPage, "3. The keyboard", again + "3. The keyboard"},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-again", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{specPage, "3. The keyboard", "5. A note opens at once.\n3. The keyboard"},
				{notesRow, `"rule": "1"`, `"rule": "5"`},
			},
		},
		"one of two rules that say the same is dropped, and the other one moves": {
			main: edits{
				{specPage, "3. The keyboard", again + "3. The keyboard"},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-again", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "A note opens", "missing": "No check."},`},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{specPage, again, "5. A note opens at once.\n"},
				{notesRow, `"rule": "1"`, `"rule": "5"`},
				{storeRow, `"rule": "4"`, `"rule": "5"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: ` + fmt.Sprintf(twin, `4 under "Behavior" of docs/spec/notes.md`),
		},
		"a dropped rule that another page says under a new number": {
			pages: map[string]string{"docs/spec/extra.md": sameWords},
			main:  edits{{storeRow, `"requirements": [`, `"requirements": [` + copied}},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{"docs/spec/extra.md", "1. A note opens", "1. A note has a name.\n2. A note opens"},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "2"`},
				{storeRow, `"rule": "1", "starts": "A note opens"`, `"rule": "1", "starts": "A note has"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: ` + fmt.Sprintf(twin, `1 under "Behavior" of docs/spec/extra.md`),
		},
		"a dropped rule that another page says under a new number, and a new copy of it": {
			pages: map[string]string{"docs/spec/extra.md": sameWords},
			main:  edits{{storeRow, `"requirements": [`, `"requirements": [` + copied}},
			add:   map[string]string{"docs/names.md": "# Names\n\n## Notes\n\n1. A note opens at once.\n"},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{"docs/spec/extra.md", "1. A note opens", "1. A note has a name.\n2. A note opens"},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "2"`},
				{storeRow, `"rule": "1", "starts": "A note opens"`, `"rule": "1", "starts": "A note has"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: ` + fmt.Sprintf(twin, `1 under "Behavior" of docs/spec/extra.md`),
		},
		"a rule gets a new number while another page changes the same words": {
			pages: map[string]string{"docs/spec/extra.md": sameWords},
			main:  edits{{storeRow, `"requirements": [`, `"requirements": [` + copied}},
			edits: edits{
				{specPage, "1. A note opens at once.\n", "5. A note opens at once.\n"},
				{"docs/spec/extra.md", "1. A note opens at once.", "1. A note opens on a phone."},
				{notesRow, `"rule": "1"`, `"rule": "5"`},
				{storeRow, `"starts": "A note opens", "missing": "No check."`, `"starts": "A note opens on a phone", "missing": "No check."`},
			},
		},
		"two rules of a page that say the same get new numbers": {
			main: edits{
				{specPage, "3. The keyboard", again + "3. The keyboard"},
				{storeRow, `"requirements": [`, `"requirements": [` + twice},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n", "5. A note opens at once.\n"},
				{specPage, again, "6. A note opens at once.\n"},
				{notesRow, `"rule": "1"`, `"rule": "5"`},
				{storeRow, `"rule": "4"`, `"rule": "6"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: ` + fmt.Sprintf(twin, `4 under "Behavior" of docs/spec/notes.md`) + "\n" +
				`25.4 ` + store + `/opens-twice: ` + fmt.Sprintf(twin, `1 under "Behavior" of docs/spec/notes.md`),
		},
		"a statement moves to another section while a third section stops saying the same": {
			main: edits{
				{contractPage, "- Names are lower case.", "- Names are lower case.\n\n## Copies\n\nA flat keeps its files."},
				{storeRow, `"requirements": [`, `"requirements": [{"id": "copies", "page": "docs/contract.md", "under": "Copies", "starts": "A flat keeps", "missing": "No check."},`},
			},
			edits: edits{
				{contractPage, "## Files\n\nA flat keeps its files.\n", "## Storage\n\nA flat keeps its files.\n\n## Files\n"},
				{contractPage, "## Copies\n\nA flat keeps its files.", "## Copies\n\nA flat keeps its copies."},
				{storeRow, `"under": "Files"`, `"under": "Storage"`},
			},
			want: `25.4 ` + store + `/keeps-files: was proven on main and names an item at another place now. On main, the statement "A flat keeps its files." under "Copies" of docs/contract.md said "A flat keeps its files.", too, and that place does not say it any more, so the requirement may name that item now. A maintainer has to accept that`,
		},
		"a rule moves to a third page while the page that said the same goes": {
			pages: map[string]string{"docs/spec/extra.md": sameWords},
			main:  edits{{storeRow, `"requirements": [`, `"requirements": [` + copied}},
			add:   map[string]string{"docs/spec/more.md": sameWords},
			drop:  []string{"docs/spec/extra.md"},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/more.md", "under": "Behavior", "rule": "1"`},
				{storeRow, copied, ``},
			},
			want: `25.4 ` + notes + `/opens-at-once: ` + fmt.Sprintf(twin, `1 under "Behavior" of docs/spec/extra.md`),
		},
		"a rule moves to another page while a page that is not scored and said the same goes": {
			pages: map[string]string{"docs/names.md": "# Names\n\n## Notes\n\n1. A note opens at once.\n"},
			add:   map[string]string{"docs/spec/extra.md": sameWords},
			drop:  []string{"docs/names.md"},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "1"`},
			},
		},
		"a rule moves to another page while a criterion says the same": {
			main: edits{{specPage, "A note opens within 200 ms", "A note opens at once."}, {notesRow, `"starts": "A note opens within"`, `"starts": "A note opens at"`}},
			add:  map[string]string{"docs/spec/extra.md": sameWords},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "1"`},
			},
		},
		"a rule moves to another page while a criterion stops saying the same": {
			main: edits{{specPage, "A note opens within 200 ms", "A note opens at once."}, {notesRow, `"starts": "A note opens within"`, `"starts": "A note opens at"`}},
			add:  map[string]string{"docs/spec/extra.md": sameWords},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{specPage, "| Speed | A note opens at once. |", "| Speed | A note opens at night. |"},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "1"`},
			},
			want: `25.4 ` + notes + `/opens-at-once: ` + strings.Replace(twin, "rule %s", `criterion "Speed" of docs/spec/notes.md`, 1),
		},
		"a rule moves to a page that says the same": {
			pages: map[string]string{"docs/spec/extra.md": sameWords},
			main:  edits{{storeRow, `"requirements": [`, `"requirements": [` + copied}},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{"docs/spec/extra.md", "1. A note opens at once.\n", "1. A note opens at once.\n2. A note opens at once.\n"},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "2"`},
			},
		},
		"a rule gets words that another page of main has": {
			pages: map[string]string{"docs/names.md": "# Names\n\n## Notes\n\n1. A note opens on a phone.\n"},
			edits: edits{{specPage, "1. A note opens at once.", "1. A note opens on a phone."}},
			want:  `25.4 ` + notes + `/opens-at-once: was proven on main and names another item now` + other,
		},
		"a proof in place of another feature's gap": {
			main: edits{{storeRow, `"requirements": [`, `"requirements": [{"id": "opens-too", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "missing": "No check."},`}},
			edits: edits{
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
				{storeRow, `"starts": "A note opens", "missing": "No check."}`, `"starts": "A note opens", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]}`},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a row whose rule main had renumbered": {
			main:  edits{{specPage, "1. A note opens at once.", "7. A note opens at once."}},
			edits: edits{{notesRow, `"rule": "1"`, `"rule": "7"`}},
		},
		"a row whose rule main had renumbered, and the rule moves to another page": {
			main: edits{{specPage, "1. A note opens at once.", "7. A note opens at once."}},
			add:  map[string]string{"docs/spec/extra.md": sameWords},
			edits: edits{
				{specPage, "7. A note opens at once.\n", ""},
				{notesRow, `"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `"page": "docs/spec/extra.md", "under": "Behavior", "rule": "1"`},
			},
		},
		"a proof on another page while the old page stays": {
			add: map[string]string{"docs/names.md": "# Names\n\n## Files\n\n- A flat keeps its files.\n"},
			edits: edits{
				{contractPage, "A flat keeps its files.\n\n", ""},
				{storeRow, `{"id": "keeps-files", "page": "docs/contract.md",`, `{"id": "stores-files", "missing": "No check.", "page": "docs/names.md",`},
			},
			want: `25.4 ` + store + `/keeps-files: was proven on main and left the rows, but docs/names.md still states the statement "A flat keeps its files." under "Files". Put it back under its id, with the checks that prove it`,
		},
		"a page dropped with its rows, whose rules begin like another page": {
			pages: map[string]string{
				"README.md":          "# App\n\n## Start\n\n1. Install the host with the script.\n2. Open the page it prints.\n",
				"docs/spec/extra.md": "# Extra\n\nStatus: implemented\n\n## Behavior\n\n1. Install the host on one machine.\n2. Open the page in a browser.\n",
			},
			main:  edits{{notesRow, "\"requirements\": [\n", "\"requirements\": [" + extra}},
			edits: edits{{notesRow, extra, "\n"}},
			drop:  []string{"docs/spec/extra.md"},
			want: `25.4 ` + notes + `/installs: was proven on main and left the rows, and its item, "Install the host on one machine.", is gone. ` +
				`If the item has new words, keep the id, with checks that prove them. If it was dropped, a maintainer has to accept that`,
		},
		"a dropped statement that another page of main says, too": {
			pages: map[string]string{"docs/names.md": "# Names\n\n## Files\n\nA flat keeps its files.\n"},
			edits: edits{
				{contractPage, "A flat keeps its files.\n\n", ""},
				{storeRow, `{"id": "keeps-files", "page": "docs/contract.md",`, `{"id": "keeps-files", "page": "docs/names.md",`},
			},
			want: `25.4 ` + store + `/keeps-files: was proven on main and names another item now, and its item, "A flat keeps its files.", is gone. ` + anotherItem,
		},
		"a dropped gap that an unscored page repeats": {
			main:  edits{{storeRow, `"checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}]`, `"missing": "No check."`}},
			pages: map[string]string{"docs/names.md": "# Names\n\n## Files\n\nA flat keeps its files.\n"},
			edits: edits{
				{contractPage, "A flat keeps its files.\n\n", ""},
				{storeRow, `,
      {"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "missing": "No check."}`, ``},
			},
		},
		"two rules that begin alike change places": {
			main: edits{
				{specPage, "3. The keyboard", "4. A note opens twice.\n3. The keyboard"},
				{notesRow, "\"requirements\": [\n", "\"requirements\": [\n" + twice},
			},
			edits: edits{
				{specPage, "1. A note opens at once.", "1. A note opens twice."},
				{specPage, "4. A note opens twice.", "4. A note opens at once."},
				{notesRow, `{"id": "opens-twice", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4"`, `{"id": "opens-twice", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`},
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1"`, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4"`},
			},
		},
		"a dropped rule whose first words another proven rule has": {
			main: edits{
				{specPage, "3. The keyboard", "4. A note opens twice.\n3. The keyboard"},
				{notesRow, "\"requirements\": [\n", "\"requirements\": [\n" + twice},
			},
			edits: edits{
				{specPage, "1. A note opens at once.\n", ""},
				{notesRow, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`, ``},
			},
			want: `25.4 ` + notes + `/opens-at-once: was proven on main and left the rows` + dropped,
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
			want: `25.4 ` + store + `/keeps-files: was proven on main and left the rows, but docs/contract.md still states the statement "A flat keeps" under "Files". Put it back under its id, with the checks that prove it`,
		},
		"a gap in a contract section that no row names any more": {
			main: edits{{storeRow, `"test": "TestWeb"}}]}`, `"test": "TestWeb"}}], "missing": "A part."}`}},
			edits: edits{
				{storeRow, `,
      {"id": "keeps-files", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps",
       "checks": [{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}], "missing": "A part."}`, ``},
				{unscored, `
  {"page": "docs/contract.md", "under": "Files", "starts": "Names are lower", "reason": "A naming convention, not a feature."}
`, ``},
			},
			want: `25.4 ` + store + `/keeps-files: is in no row and not on the unscored list any more, but docs/contract.md still states the statement "A flat keeps" under "Files"`,
		},
		"action removed": {
			edits: edits{
				{notesRow, `"speed": [
      {"id": "open-note", "action": "Open a note", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md",
       "scenario": "` + notesJS + `", "data": "internal/notes/benchdata"}
    ]`, `"no_speed": "Nobody waits."`},
				{storeRow, `, "scored_by": ["notebook.notes"]`, ``},
			},
			drop: []string{notesResult},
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
				`25.8 ` + notes + `/open-page: the action is new and has no times in docs/scoreboard/results/notebook.notes.json. When it cannot be measured yet, a maintainer has to accept that` + "\n" +
				`25.1 ` + notesResult + `: holds times of open-note, which the row does not name`,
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
			onMain := gateFiles(t)
			maps.Copy(onMain, c.pages)
			for _, e := range c.main {
				edit(t, onMain, e[0], e[1], e[2])
			}
			r := pullRequest(t, onMain, func(files map[string]string) {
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

// TestProvenWithNewWords covers pull requests that change the words of a
// proven rule. Its proof has to stay under the same id, and the report asks
// for a look at the checks.
func TestProvenWithNewWords(t *testing.T) {
	const rule, row = "1. A note opens at once.", `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens",
       "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`
	const lost = "25.4 docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: was proven on main and "
	const dropped = `, and its item, "A note opens at once.", is gone. If the item has new words, keep the id, with checks that prove them. If it was dropped, a maintainer has to accept that`
	const other = `, and its item, "A note opens at once.", is gone. ` + anotherItem
	const listed = "- `notebook.notes/opens-at-once`: rule 1 under \"Behavior\" of docs/spec/notes.md, "
	const list = rule + "\n   - On a phone, too.\n   - Also without a\n     network."
	for name, c := range map[string]struct {
		main  [3]string // edit of main
		edits [][3]string
		want  string // findings
		lines string // of the report
	}{
		"a list below it changes": {
			main:  [3]string{specPage, rule, list},
			edits: [][3]string{{specPage, "On a phone, too.", "Not on a phone."}},
			lines: listed + `"A note opens", below its first paragraph`,
		},
		"it gets a list": {
			edits: [][3]string{{specPage, rule, list}},
			lines: listed + `"A note opens", below its first paragraph`,
		},
		"it loses its list and gets a new number": {
			main:  [3]string{specPage, rule, list},
			edits: [][3]string{{specPage, list, "7. A note opens at once."}, {notesRow, `"rule": "1"`, `"rule": "7"`}},
			lines: strings.Replace(listed, "rule 1", "rule 7", 1) + `"A note opens", below its first paragraph`,
		},
		"it gets a new number, and its list has other line breaks": {
			main:  [3]string{specPage, rule, list},
			edits: [][3]string{{specPage, list, "7. A note opens at once.\n\n    - On a phone,\n      too.\n    - Also without a network."}, {notesRow, `"rule": "1"`, `"rule": "7"`}},
		},
		"it changes, and so does the list below it": {
			main:  [3]string{specPage, rule, list},
			edits: [][3]string{{specPage, rule, "1. A note opens within a second."}, {specPage, "On a phone, too.", "Not on a phone."}},
			lines: listed + `"A note opens"`,
		},
		"a list below a rule that was never proven changes": {
			main:  [3]string{specPage, "3. The keyboard alone is enough.", "3. The keyboard alone is enough.\n   - In a table, too."},
			edits: [][3]string{{specPage, "In a table, too.", "Not in a table."}},
		},
		"the same id": {
			edits: [][3]string{{specPage, rule, "1. Every note opens at once."}, {notesRow, `"starts": "A note opens",`, `"starts": "Every note opens",`}},
			lines: listed + `"Every note opens"`,
		},
		"the same first words": {
			edits: [][3]string{{specPage, rule, "1. A note opens within a second."}},
			lines: listed + `"A note opens"`,
		},
		"the same first words with a new id": {
			edits: [][3]string{{specPage, rule, "1. A note opens within a second."}, {notesRow, `"id": "opens-at-once"`, `"id": "opens-soon"`}},
			want:  lost + `left the rows, but docs/spec/notes.md still states rule 1 under "Behavior". Put it back under its id, with the checks that prove it`,
		},
		"a new number, too": {
			edits: [][3]string{{specPage, rule, "7. Every note opens at once."}, {notesRow, `"rule": "1", "starts": "A note opens",`, `"rule": "7", "starts": "Every note opens",`}},
			lines: strings.Replace(listed, "rule 1", "rule 7", 1) + `"Every note opens"`,
		},
		"a new id without a proof": {
			edits: [][3]string{{specPage, rule, "1. Every note opens at once."}, {notesRow, row, `{"id": "opens-soon", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "Every note opens", "missing": "No check."},`}},
			want:  lost + "left the rows" + dropped,
		},
		"the id names another rule": {
			edits: [][3]string{{specPage, rule, "1. Every note opens at once."}, {notesRow, row, `{"id": "opens-soon", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "Every note opens", "missing": "No check."},
      {"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "2", "starts": "A note keeps", "checks": [{"go": "./internal/notes", "tests": ["TestNotes"]}]},`}},
			want: lost + "names another item now" + other,
		},
		"new words with the same id and no proof": {
			edits: [][3]string{{specPage, rule, "1. Every note opens at once."}, {notesRow, row, `{"id": "opens-at-once", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "Every note opens", "missing": "No check."},`}},
			want:  lost + "is not any more: No check. Name checks that cover the whole rule",
		},
		"back to an open question": {
			edits: [][3]string{{specPage, rule + "\n", ""}, {specPage, "## Current state", "## Open questions\n\n" + rule + "\n\n## Current state"}, {notesRow, row, ""}},
			want:  lost + "left the rows" + dropped,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			onMain := gateFiles(t)
			if c.main[0] != "" {
				edit(t, onMain, c.main[0], c.main[1], c.main[2])
			}
			r := pullRequest(t, onMain, func(files map[string]string) {
				for _, e := range c.edits {
					edit(t, files, e[0], e[1], e[2])
				}
			})
			g := r.gate("")
			if got := g.findingLines(); got != c.want {
				t.Errorf("findings:\n%s\nwant:\n%s", got, c.want)
			}
			if c.want != "" && !r.gate(codeOf(t, g)).Passes() {
				t.Error("a maintainer cannot accept it")
			}
			_, section, found := strings.Cut(g.Text, "\n## Proven, with new words\n\n")
			_, lines, _ := strings.Cut(section, "\n\n")
			lines, _, _ = strings.Cut(lines, "\n\n")
			if found != (c.lines != "") || strings.TrimSpace(lines) != c.lines {
				t.Errorf("report:\n%s\nwant the line:\n%s", g.Text, c.lines)
			}
		})
	}
}

// TestGateWithRowsOfAnotherVersion covers pull requests that change the form
// of the rows, or repair them.
func TestGateWithRowsOfAnotherVersion(t *testing.T) {
	t.Parallel()
	type change = func(files map[string]string)
	replace := func(file, old, with string) change {
		return func(files map[string]string) { edit(t, files, file, old, with) }
	}
	run := func(before, change change) *repo {
		r := &repo{t: t, root: t.TempDir()}
		r.git("init", "-q", "-b", "main")
		onMain := gateFiles(t)
		before(onMain)
		writeFiles(t, r.root, onMain) // without pages, which cannot be generated
		r.git("add", "-A")
		r.git("commit", "-q", "-m", "main")
		r.git("checkout", "-q", "-b", "pr")
		files := gateFiles(t)
		change(files)
		r.commit(files)
		r.git("checkout", "-q", "main")
		r.git("merge", "-q", "--no-ff", "-m", "merge", "pr")
		return r
	}
	same := func(map[string]string) {}

	const field = `"no_speed": "Nobody waits for it by itself.",`
	if g := run(replace(storeRow, field, field+` "old_field": 1,`), same).gate(""); !g.Passes() {
		t.Errorf("a field that is not used any more: findings:\n%s", g.findingLines())
	}
	if g := run(func(files map[string]string) { delete(files, generated) }, same).gate(""); !g.Passes() {
		t.Errorf("a file that main does not have yet: findings:\n%s", g.findingLines())
	}
	lost := replace(storeRow, `"test": "TestWeb"}}]}`, `"test": "TestWeb"}}], "missing": "A part."}`)
	if got := run(replace(storeRow, field, field+` "old_field": 1,`), lost).gate("").findingLines(); !strings.Contains(got, "25.4 docs/scoreboard/features/platform.json: platform.store/keeps-files: was proven on main") {
		t.Errorf("a lost proof beside such a field: findings:\n%s", got)
	}

	// A field that every row has and that has another name now.
	for old, what := range map[string]string{
		`"requirements": [
      {"id": "keeps-text"`: `platform.store has no "requirements"`,
		field:                `platform.store has neither "speed" nor "no_speed"`,
		`"checks": [{"node"`: `platform.store/keeps-files has none of "checks", "missing" and "not_built"`,
	} {
		want := "25.4 docs/scoreboard/features/platform.json: cannot be read on main, so nobody can see whether a proof is lost: " + what
		if got := run(replace(storeRow, old, strings.Replace(old, `"`, `"old_`, 1)), same).gate("").findingLines(); got != want {
			t.Errorf("a field with another name: findings:\n%s\nwant:\n%s", got, want)
		}
	}
	const measured = `"scenario": "` + notesJS + `", "data"`
	if got := run(replace(notesRow, measured, `"script": "`+notesJS+`", "data"`), same).gate("").findingLines(); !strings.HasSuffix(got, `: notebook.notes/open-note has neither "scenario" nor "not_measured"`) {
		t.Errorf("a scenario under another name: findings:\n%s", got)
	}

	// The features of the file are not taken for new ones, and those of other
	// files are.
	broken := replace(notesRow, "\n]}\n", "\n]\n")
	repair := run(broken, same)
	const want = `25.4 docs/scoreboard/features/notebook.json: cannot be read on main, so nobody can see whether a proof is lost: unexpected EOF`
	unproven := run(broken, replace(storeRow, "\n]}\n", `,
  {"id": "platform.sync", "name": "Sync", "what": "Two hosts agree.", "paths": ["internal/notes/sync.go"], "requirements": [], "no_speed": "Nobody waits.", "links": []}
]}
`))
	if got := unproven.gate("").findingLines(); !strings.HasPrefix(got, want+"\n25.7 ") {
		t.Errorf("a new feature in a file that main can read: findings:\n%s", got)
	}
	all := run(func(files map[string]string) {
		broken(files)
		edit(t, files, storeRow, "\n]}\n", "\n]\n")
	}, same)
	if got := all.gate("").findingLines(); got != want+"\n"+strings.Replace(want, "notebook", "platform", 1) {
		t.Errorf("no file of main can be read: findings:\n%s", got)
	}
	g := repair.gate("")
	if got := g.findingLines(); got != want {
		t.Fatalf("rows that are repaired: findings:\n%s\nwant:\n%s", got, want)
	}
	code := codeOf(t, g)
	if !repair.gate(code).Passes() {
		t.Error("a maintainer cannot accept the repair")
	}
	lostNote := replace(notesRow, `"tests": ["TestNotes"]}]}`, `"tests": ["TestNotes"]}], "missing": "A part."}`)
	if run(broken, lostNote).gate(code).Passes() {
		t.Error("the acceptance covers other rows in place of the unreadable ones")
	}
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
		if got := g.findingLines(); got != needsTimes {
			t.Errorf("findings:\n%s\nwant:\n%s", got, needsTimes)
		}
		if !strings.Contains(g.Text, "| Store (`platform.store`) |") {
			t.Errorf("the report does not name the changed feature:\n%s", g.Text)
		}
	})
	t.Run("an older branch with a new file", func(t *testing.T) {
		r := older(map[string]string{"internal/notes/web/new.js": "1", "internal/notes/late.go": "package notes\n"})
		want := needsTimes + "\n" + `25.1 internal/notes/late.go: this shipped file belongs to no feature. Add it to "paths" of its feature in docs/scoreboard/features/, or to docs/scoreboard/unscored.json with a reason. ` +
			`Files beside it belong to notebook.notes, platform.store`
		if got := r.gate("").findingLines(); got != want {
			t.Errorf("findings:\n%s\nwant:\n%s", got, want)
		}
	})
}

var codeRE = regexp.MustCompile(`(?m)^/scoreboard accept ([0-9a-f]{32})$`)

func codeOf(t *testing.T, g *GateReport) string {
	t.Helper()
	m := codeRE.FindStringSubmatch(g.Text)
	if m == nil {
		t.Fatalf("the report has no code:\n%s", g.Text)
	}
	return m[1]
}

// TestAcceptanceCode checks that a code belongs to everything a finding says.
func TestAcceptanceCode(t *testing.T) {
	first := Finding{Rule: ruleWorse, File: notesRow, Feature: "notebook.notes", Item: "open-note", Message: "slower", Values: []string{"1", "2"}}
	code := acceptanceCode([]Finding{first})
	for name, change := range map[string]func(*Finding){
		"rule":    func(f *Finding) { f.Rule = ruleProof },
		"feature": func(f *Finding) { f.Feature = "notebook.paint" },
		"item":    func(f *Finding) { f.Item = "save-note" },
		"message": func(f *Finding) { f.Message = "removed" },
		"values":  func(f *Finding) { f.Values = []string{"1", "3"} },
		"file":    func(f *Finding) { f.File = storeRow },
	} {
		other := first
		change(&other)
		if acceptanceCode([]Finding{other}) == code {
			t.Errorf("another %s has the same code", name)
		}
	}
	second := Finding{Rule: ruleProof, Feature: "notebook.paint", Message: "lost"}
	if acceptanceCode([]Finding{first, second}) != acceptanceCode([]Finding{second, first}) {
		t.Error("the code depends on the order of the findings")
	}
	if got := acceptanceCode([]Finding{first, {Rule: ruleRows, Message: "missing"}}); got != code {
		t.Error("a finding that cannot be accepted changes the code")
	}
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

	// An action may go because another feature measures it. The acceptance is
	// for that feature.
	const speed = `"speed": [
      {"id": "open-note", "action": "Open a note", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md",
       "scenario": "` + notesJS + `", "data": "internal/notes/benchdata"}
    ]`
	by := func(id string) string {
		return codeOf(t, run([][3]string{{notesRow, speed, `"no_speed": "Another feature measures it.", "scored_by": ["` + id + `"]`}}, nil).gate(""))
	}
	if by("notebook.editor") == by("notebook.paint") {
		t.Error("the acceptance of a removed action does not depend on the feature that measures it")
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

// TestNoticeOfWhatJudges changes a file in each place that decides the
// verdict, and two others.
func TestNoticeOfWhatJudges(t *testing.T) {
	t.Parallel()
	judged := []string{
		".github/actions/setup-go/action.yml", ".github/workflows/ci.yml", ".github/workflows/scoreboard.yml",
		"docs/scoreboard/generated.json", "docs/scoreboard/unscored.json",
		"internal/doccheck/doccheck.go", "internal/notes/benchdata/gen.go", "internal/scoreboard/gate.go",
		"scripts/ci-test.sh", "scripts/lib/page.mjs", notesJS,
	}
	g := pullRequest(t, gateFiles(t), func(files map[string]string) {
		for _, f := range append([]string{"go.mod", "docs/other.md"}, judged...) {
			files[f] += "\n"
		}
	}).gate("")
	want := "# Feature scoreboard\n\n> This pull request changes how it is judged. Read these changes before you trust the result: `" + strings.Join(judged, "`, `") + "`\n\n**"
	if !strings.HasPrefix(g.Text, want) {
		t.Errorf("report:\n%s\nwant it to start with:\n%s", g.Text, want)
	}

	// The data of a scenario counts when only one side names it.
	const data = "internal/notes/benchdata/gen.go"
	named, unnamed := gateFiles(t), gateFiles(t)
	edit(t, unnamed, notesRow, `, "data": "internal/notes/benchdata"`, "")
	for name, sides := range map[string][2]map[string]string{"main": {named, unnamed}, "the merge": {unnamed, named}} {
		g := pullRequest(t, sides[0], func(files map[string]string) {
			files[notesRow] = sides[1][notesRow]
			files[data] += "\n"
		}).gate("")
		if notice, _, _ := strings.Cut(g.Text, "\n\n**"); !strings.Contains(notice, data) {
			t.Errorf("no notice of data that only %s names:\n%s", name, g.Text)
		}
	}
}

func TestCodeList(t *testing.T) {
	if got, want := codeList([]string{"a.go", "b`c **d** | e\nf"}), "`a.go`, `b\\x60c **d** \\x7c e\\nf`"; got != want {
		t.Errorf("codeList = %s, want %s", got, want)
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

> This pull request changes how it is judged. Read these changes before you trust the result: ` + "`scripts/lib/page.mjs`" + `

**Fails** with 2 findings.

## Findings

- ` + needsTimes + `
- 25.6 docs/scoreboard/features/notebook.json: notebook.notes/open-note: the target went up from 200 ms to 300 ms

A person with write access can accept this. They comment the line below on the pull request and run this check again.

` + "```text\n/scoreboard accept " + code + "\n```" + `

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
