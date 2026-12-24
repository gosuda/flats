package scoreboard

import (
	"slices"
	"strings"
	"testing"
)

const (
	notesRow = "docs/scoreboard/features/notebook.json"
	storeRow = "docs/scoreboard/features/platform.json"
	unscored = "docs/scoreboard/unscored.json"
)

// rowFindings are the findings of 25.1; the pages of the fixture are not
// generated.
func rowFindings(t *testing.T, files map[string]string) []string {
	t.Helper()
	c, err := inspect(treeOf(files))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range c.findings {
		if f.Rule != "25.1" {
			t.Errorf("finding of rule %s: %s", f.Rule, f)
		}
		out = append(out, f.String())
	}
	return out
}

func TestCompleteRowsHaveNoFindings(t *testing.T) {
	if got := rowFindings(t, fixtureFiles()); len(got) > 0 {
		t.Errorf("findings:\n%s", strings.Join(got, "\n"))
	}
}

func TestRowFindings(t *testing.T) {
	type replacement struct{ file, old, with string }
	for name, c := range map[string]struct {
		change replacement
		add    map[string]string
		want   []string
	}{
		"unknown field": {
			change: replacement{storeRow, `"links": []`, `"links": [], "score": 100`},
			want:   []string{`docs/scoreboard/features/platform.json: json: unknown field "score"`},
		},
		"wrong table": {
			change: replacement{notesRow, `"id": "notebook.notes"`, `"id": "sheet.notes"`},
			want: []string{
				`docs/scoreboard/features/notebook.json: sheet.notes: the id has to start with "notebook." in this file`,
				`docs/scoreboard/features/platform.json: platform.store: "scored_by" names notebook.notes, which is no feature`,
			},
		},
		"duplicate requirement": {
			change: replacement{notesRow, `"id": "keyboard-alone"`, `"id": "opens-at-once"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes: two requirements have the id opens-at-once`},
		},
		"pattern without a file": {
			change: replacement{notesRow, `"internal/notes/web/*.js"]`, `"internal/notes/web/*.js", "internal/notes/old.go"]`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes: "paths" has internal/notes/old.go, which matches no file; remove it`},
		},
		"file without an owner": {
			change: replacement{notesRow, `"internal/notes/web/*.js"]`, `"internal/notes/web/testdata/*"]`},
			want: []string{`internal/notes/web/app.js: this shipped file belongs to no feature. Add it to "paths" of its feature in docs/scoreboard/features/, ` +
				`or to docs/scoreboard/unscored.json with a reason. Files beside it belong to notebook.notes, platform.store`},
		},
		"rule without a row": {
			change: replacement{"docs/spec/notes.md", "3. The keyboard", "4. Two people write at once.\n3. The keyboard"},
			want: []string{`docs/spec/notes.md:9: rule 4 under "Behavior" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` +
				`{"id": "...", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "Two people write at once."}`},
		},
		"criterion without a row": {
			change: replacement{"docs/spec/notes.md", "| Speed |", "| Size | At most 1 MB |\n| Speed |"},
			want: []string{`docs/spec/notes.md:15: criterion "Size" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` +
				`{"id": "...", "page": "docs/spec/notes.md", "criterion": "Size", "starts": "At most 1 MB"}`},
		},
		"statement without a row": {
			change: replacement{"docs/contract.md", "- Names", "A second paragraph.\n\n- Names"},
			want: []string{`docs/contract.md:7: the statement "A second paragraph." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` +
				`{"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A second paragraph."}`},
		},
		"number used twice": {
			change: replacement{"docs/spec/notes.md", "3. The keyboard", "2. The keyboard"},
			want: []string{
				`docs/scoreboard/features/notebook.json: notebook.notes/keyboard-alone: docs/spec/notes.md has no rule 3 under "Behavior"`,
				`docs/spec/notes.md:9: rule 2 stands twice under "Behavior"; give each rule its own number`,
			},
		},
		"rule with other words": {
			change: replacement{"docs/spec/notes.md", "1. A note opens at once.", "1. A page opens at once."},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: rule 1 under "Behavior" of docs/spec/notes.md does not start with "A note opens". It says "A page opens at once."`},
		},
		"unknown heading": {
			change: replacement{storeRow, `"under": "Files"`, `"under": "File"`},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: docs/contract.md has no heading "File"`, `docs/contract.md:5: the statement "A flat keeps its files." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": {"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps its files."}`},
		},
		"words that fit two statements": {
			change: replacement{"docs/contract.md", "- Names", "A flat keeps its name.\n\n- Names"},
			want: []string{
				`docs/contract.md:5: the statement "A flat keeps its files." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": {"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps its files."}`,
				`docs/contract.md:7: the statement "A flat keeps its name." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": {"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps its name."}`,
				`docs/scoreboard/features/platform.json: platform.store/keeps-files: "A flat keeps" fits 2 statements under "Files" of docs/contract.md; quote more words`,
			},
		},
		"page that is not scored": {
			change: replacement{"docs/spec/notes.md", "Status: partly implemented", "Status: planned"},
			want: []string{
				`docs/scoreboard/features/notebook.json: notebook.notes/keyboard-alone: docs/spec/notes.md is planned, so its rules and criteria are not scored`,
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: docs/spec/notes.md is planned, so its rules and criteria are not scored`,
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-in-time: docs/spec/notes.md is planned, so its rules and criteria are not scored`,
				`docs/scoreboard/features/platform.json: platform.store/keeps-text: docs/spec/notes.md is planned, so its rules and criteria are not scored`,
			},
		},
		"page without a status": {
			change: replacement{"docs/spec/notes.md", "Status: partly implemented", "Status: done"},
			want: []string{
				`docs/scoreboard/features/notebook.json: notebook.notes/keyboard-alone: docs/spec/notes.md is not a spec page with a status line`,
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: docs/spec/notes.md is not a spec page with a status line`,
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-in-time: docs/spec/notes.md is not a spec page with a status line`,
				`docs/scoreboard/features/platform.json: platform.store/keeps-text: docs/spec/notes.md is not a spec page with a status line`,
				`docs/spec/notes.md: the page has no status line. Start it with "Status: implemented", "partly implemented", "planned" or "proposed"`,
			},
		},
		"unknown test": {
			change: replacement{notesRow, `"tests": ["TestNotes"]`, `"tests": ["helper", "TestGone/case"]`},
			want: []string{
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: ./internal/notes has no test TestGone`,
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: ./internal/notes has no test helper`,
			},
		},
		"unknown job": {
			change: replacement{notesRow, `"tests": ["TestNotes"]`, `"tests": ["TestNotes"], "job": "windows"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: .github/workflows/ci.yml has no job windows`},
		},
		"unknown Node title": {
			change: replacement{storeRow, `"tests": ["opens a note"]`, `"tests": ["it's \"kept\"", "opens a"]`},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: internal/notes/web/testdata/app.test.mjs has no test "opens a"`},
		},
		"Node file that can skip": {
			change: replacement{storeRow, `app.test.mjs", "tests": ["opens a note"]`, `skips.test.mjs", "tests": ["opens"]`},
			want: []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: internal/notes/web/testdata/skips.test.mjs uses skip, todo or only, so nobody would notice a skipped case. ` +
				`Name the Go test that starts it as a "go" check, or say what is "missing"`},
		},
		"Node file outside the job": {
			change: replacement{storeRow, `"via": {"go": "./internal/notes", "test": "TestWeb"}`, `"via": {"job": "docs-web"}`},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: docs-web does not run internal/notes/web/testdata/app.test.mjs; it runs internal/apps/docs/_web/src/*.test.js`},
		},
		"script in a job that does not run it": {
			change: replacement{notesRow, `{"go": "./internal/notes", "tests": ["TestNotes"]}`, `{"script": "scripts/install-smoke.sh", "prints": ["== fresh install"], "job": "test"}`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: the job test does not run scripts/install-smoke.sh`},
		},
		"only a manual check": {
			change: replacement{notesRow, `{"go": "./internal/notes", "tests": ["TestNotes"]}`, `{"manual": "node scripts/e2e.mjs", "tests": ["opens"]}`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: a check that a person starts proves nothing; say what is "missing"`},
		},
		"neither checks nor missing": {
			change: replacement{notesRow, `,
       "missing": "No check measures it."`, ``},
			want: []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-in-time: needs "checks", "missing" or "not_built"`},
		},
		"not built, but not said so": {
			change: replacement{"docs/spec/notes.md", "Rule 3 is not built yet.", "All rules are built."},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/keyboard-alone: "Current state" of docs/spec/notes.md does not say "Rule 3 is not built yet."`},
		},
		"neither speed nor a reason": {
			change: replacement{storeRow, `"no_speed": "Nobody waits for it by itself.", "scored_by": ["notebook.notes"],`, ``},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store: needs "speed" or "no_speed" with the reason`},
		},
		"action without scenario or reason": {
			change: replacement{notesRow, `"source": "docs/spec/notes.md",
       "not_measured": "The scenarios of this area are not written yet."`, `"source": "docs/spec/notes.md"`},
			want: []string{`docs/scoreboard/features/notebook.json: notebook.notes/open-note: needs "scenario", or "not_measured" with the reason`},
		},
		"unknown statistic": {
			change: replacement{notesRow, `"p95"`, `"mean"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/open-note: "statistic" is p95, median or max, not "mean"`},
		},
		"scenario with a foreign import": {
			change: replacement{notesRow, `"not_measured": "The scenarios of this area are not written yet."`, `"scenario": "scripts/scoreboard/notebook/open.mjs"`},
			add:    map[string]string{"scripts/scoreboard/notebook/open.mjs": "import { a } from '../../lib/a.mjs';\nimport b from \"../../board-perf/b.mjs\";\nimport 'node:fs';\n"},
			want:   []string{`scripts/scoreboard/notebook/open.mjs: imports ../../board-perf/b.mjs. A scenario imports only files under scripts/scoreboard/ and scripts/lib/`},
		},
		"unknown link target": {
			change: replacement{notesRow, `"to": "platform.store"`, `"to": "platform.stores"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes: a link names platform.stores, which is no feature`},
		},
		"unknown link file": {
			change: replacement{notesRow, `"kind": "calls", "file": "internal/notes/notes.go"`, `"kind": "calls", "file": "internal/notes/gone.go"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes: the link to platform.store names internal/notes/gone.go, which does not exist`},
		},
		"scored and unscored": {
			change: replacement{unscored, `{"unscored": [`, `{"unscored": [
  {"page": "docs/spec/notes.md", "under": "Behavior", "rule": "1", "starts": "A note opens", "reason": "Not needed."},`},
			want: []string{`docs/scoreboard/unscored.json: rule 1 under "Behavior" of docs/spec/notes.md is also in the row of notebook.notes; remove one of the two`},
		},
		"unscored without a reason": {
			change: replacement{unscored, `"A naming convention, not a feature."`, `""`},
			want:   []string{`docs/scoreboard/unscored.json: the statement "Names are lower" under "Files" of docs/contract.md needs a "reason"`},
		},
		"unscored pattern that is not needed": {
			change: replacement{unscored, `{"unscored": [`, `{"unscored": [
  {"path": "internal/notes/*.go", "reason": "Not a feature."},`},
			want: []string{`docs/scoreboard/unscored.json: internal/notes/*.go matches no shipped file without an owner; remove it`},
		},
		"generated file without features": {
			change: replacement{"docs/scoreboard/generated.json", `[]`, `[{"files": "internal/notes/web/app.js", "sources": ["internal/notes/web/src/**"], "pins": ["Makefile"], "records": [], "stands_for": ["notebook.note"]}]`},
			want: []string{
				`docs/scoreboard/generated.json: internal/notes/web/app.js: "pins" has Makefile, which does not exist`,
				`docs/scoreboard/generated.json: internal/notes/web/app.js: "sources" has internal/notes/web/src/**, which matches no file`,
				`docs/scoreboard/generated.json: internal/notes/web/app.js: "stands_for" names notebook.note, which is no feature`,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := fixtureFiles()
			edit(t, files, c.change.file, c.change.old, c.change.with)
			for f, s := range c.add {
				files[f] = s
			}
			slices.Sort(c.want)
			if got := rowFindings(t, files); !slices.Equal(got, c.want) {
				t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
			// Broken rows are reported, not generated into a crash.
			if _, err := Audit(treeOf(files)); err != nil {
				t.Errorf("audit: %v", err)
			}
		})
	}
}

func TestList(t *testing.T) {
	c, err := inspect(treeOf(fixtureFiles()))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"criterion\tdocs/spec/notes.md\tSpeed\t15",
		"file\tcmd/flats/main.go",
		"file\tinternal/notes/notes.go",
		"file\tinternal/notes/sync.go",
		"file\tinternal/notes/web/app.js",
		"rule\tdocs/spec/notes.md\tBehavior\t1\t7",
		"rule\tdocs/spec/notes.md\tBehavior\t2\t8",
		"rule\tdocs/spec/notes.md\tBehavior\t3\t9",
		"statement\tdocs/contract.md\tFiles\t5",
		"statement\tdocs/contract.md\tFiles\t7",
	}, "\n") + "\n"
	if got := c.list(); got != want {
		t.Errorf("list:\n%s\nwant:\n%s", got, want)
	}
}
