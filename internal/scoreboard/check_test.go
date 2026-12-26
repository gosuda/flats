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
		"text after the rows": {
			change: replacement{storeRow, "\n]}\n", "\n]}\n{}\n"},
			want:   []string{`docs/scoreboard/features/platform.json: there is more after the JSON value`},
		},
		"null in place of a feature": {
			change: replacement{storeRow, `{"features": [`, `{"features": [null,`},
			want:   []string{`docs/scoreboard/features/platform.json: "features" holds null in place of a feature`},
		},
		"files that nobody reads": {
			change: replacement{storeRow, "\n]}\n", "\n]}\n\n"},
			add: map[string]string{
				"docs/scoreboard/features/notebooks.json":     `{"features": []}`,
				"docs/scoreboard/results/notebook.notes.json": `{"feature": "notebook.notes", "actions": {}}`,
				"docs/scoreboard/results/nobody.json":         `{"feature": "nobody", "actions": {}}`,
				"docs/scoreboard/results/notes.txt":           "",
			},
			want: []string{
				`docs/scoreboard/features/notebooks.json: no table has this name, so nobody reads the file`,
				`docs/scoreboard/results/nobody.json: no feature has this id, so nobody reads the file`,
				`docs/scoreboard/results/notes.txt: no feature has this id, so nobody reads the file`,
			},
		},
		"two features with one id": {
			change: replacement{storeRow, "\n]}\n", `,
  {"id": "platform.store", "name": "Store", "what": "Again.", "paths": ["internal/notes/sync.go"], "requirements": [], "no_speed": "Nobody waits.", "links": []}
]}
`},
			want: []string{`docs/scoreboard/features/platform.json: platform.store: two features have this id`},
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
			want: []string{`docs/spec/notes.md:9: rule 4 under "Behavior" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" +
				`{"id": "...", "page": "docs/spec/notes.md", "under": "Behavior", "rule": "4", "starts": "Two people write at once."}` + "`"},
		},
		"criterion without a row": {
			change: replacement{"docs/spec/notes.md", "| Speed |", "| Size | At most 1 MB |\n| Speed |"},
			want: []string{`docs/spec/notes.md:15: criterion "Size" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" +
				`{"id": "...", "page": "docs/spec/notes.md", "criterion": "Size", "starts": "At most 1 MB"}` + "`"},
		},
		"statement without a row": {
			change: replacement{"docs/contract.md", "- Names", "A second paragraph.\n\n- Names"},
			want: []string{`docs/contract.md:7: the statement "A second paragraph." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" +
				`{"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A second paragraph."}` + "`"},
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
		"requirements left out": {
			change: replacement{storeRow, "\n]}\n", `,
  {"id": "platform.sync", "name": "Sync", "what": "Two hosts agree.", "paths": ["internal/notes/notes.go"], "no_speed": "Nobody waits.", "links": []}
]}
`},
			want: []string{`docs/scoreboard/features/platform.json: platform.sync: needs "requirements"`},
		},
		"unknown heading": {
			change: replacement{storeRow, `"under": "Files"`, `"under": "File"`},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: docs/contract.md has no heading "File"`, `docs/contract.md:5: the statement "A flat keeps its files." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" + `{"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps its files."}` + "`"},
		},
		"words that fit two statements": {
			change: replacement{"docs/contract.md", "- Names", "A flat keeps its name.\n\n- Names"},
			want: []string{
				`docs/contract.md:5: the statement "A flat keeps its files." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" + `{"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps its files."}` + "`",
				`docs/contract.md:7: the statement "A flat keeps its name." under "Files" is in no row. Add it to "requirements" of its feature in docs/scoreboard/features/, with "checks" or "missing": ` + "`" + `{"id": "...", "page": "docs/contract.md", "under": "Files", "starts": "A flat keeps its name."}` + "`",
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
			change: replacement{notesRow, `"tests": ["TestNotes"]`, `"tests": ["helper", "TestGone/case", "TestNotes/two words"]`},
			want: []string{
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: ./internal/notes has no test TestGone`,
				`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: ./internal/notes has no test helper`,
			},
		},
		"Go check without tests": {
			change: replacement{notesRow, `"tests": ["TestNotes"]`, `"tests": []`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: ./internal/notes: name its "tests"`},
		},
		"Node check without tests": {
			change: replacement{storeRow, `"tests": ["opens a note"]`, `"tests": []`},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: internal/notes/web/testdata/app.test.mjs: name its "tests"`},
		},
		"two forms in one check": {
			change: replacement{notesRow, `"tests": ["TestNotes"]`, `"tests": ["TestNotes"], "script": "scripts/install-smoke.sh"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: a check has exactly one of "go", "node", "script" and "manual"`},
		},
		"skip without a reason": {
			change: replacement{notesRow, `"tests": ["TestNotes"]`, `"tests": ["TestNotes"], "skips": {"TestNotes/slow": ""}`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: "skips" needs a reason for TestNotes/slow`},
		},
		"unknown job": {
			change: replacement{notesRow, `"tests": ["TestNotes"]`, `"tests": ["TestNotes"], "job": "windows"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: .github/workflows/ci.yml has no job windows`},
		},
		"unknown Node title": {
			change: replacement{storeRow, `"tests": ["opens a note"]`, `"tests": ["it's \"kept\"", "opens a"]`},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: internal/notes/web/testdata/app.test.mjs has no case test("opens a", …) that starts a line and has its function, or plain options, after the title`},
		},
		"Node file that can skip": {
			change: replacement{storeRow, `app.test.mjs", "tests": ["opens a note"]`, `skips.test.mjs", "tests": ["opens"]`},
			want: []string{`docs/scoreboard/features/platform.json: platform.store/keeps-files: internal/notes/web/testdata/skips.test.mjs uses skip, todo or only, or describe or suite without a title and options that are written out, so nobody would notice a skipped case. ` +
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
		"not built, with a quote that says nothing": {
			change: replacement{notesRow, `"Rule 3 is not built yet."`, `"is"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/keyboard-alone: "not_built" quotes at least 4 words of "Current state", not "is"`},
		},
		"not built, with a mark in place of a word": {
			change: replacement{notesRow, `"Rule 3 is not built yet."`, `"- Rule 3 is"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/keyboard-alone: "not_built" quotes at least 4 words of "Current state", not "- Rule 3 is"`},
		},
		"not built, with a blank quote": {
			change: replacement{notesRow, `"Rule 3 is not built yet."`, `" "`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/keyboard-alone: "not_built" quotes at least 4 words of "Current state", not " "`},
		},
		"speed with a reason for none": {
			change: replacement{notesRow, `"speed": [`, `"no_speed": "Nobody waits.", "speed": [`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes: has "speed", so "no_speed" and "scored_by" have to go`},
		},
		"scored by a feature without speed": {
			change: replacement{storeRow, `"scored_by": ["notebook.notes"]`, `"scored_by": ["platform.store"]`},
			want:   []string{`docs/scoreboard/features/platform.json: platform.store: "scored_by" names platform.store, which has no "speed"`},
		},
		"target of nothing": {
			change: replacement{notesRow, `"target_ms": 200`, `"target_ms": 0`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes/open-note: needs "action" and a "target_ms" above 0`},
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
		"scenario in another place": {
			change: replacement{notesRow, `"not_measured": "The scenarios of this area are not written yet."`, `"scenario": "scripts/open.mjs"`},
			add:    map[string]string{"scripts/open.mjs": "'use strict';\n"},
			want:   []string{`scripts/open.mjs: a scenario lies under scripts/scoreboard/`},
		},
		"unknown kind of link": {
			change: replacement{notesRow, `"kind": "calls"`, `"kind": "uses"`},
			want:   []string{`docs/scoreboard/features/notebook.json: notebook.notes: the kind of the link to platform.store is one of calls, shares-store, shares-protocol, shares-ui, not "uses"`},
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
		"unscored section whose heading stands twice": {
			change: replacement{unscored, `{"unscored": [`, `{"unscored": [
  {"page": "docs/other.md", "under": "Terms", "reason": "Only explains."},`},
			add:  map[string]string{"docs/other.md": "# Other\n\n## Terms\n\nOne.\n\n## Terms\n\nTwo.\n"},
			want: []string{`docs/scoreboard/unscored.json: docs/other.md has the heading "Terms" 2 times`},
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
		"record of a generated file that is another file": {
			change: replacement{"docs/scoreboard/generated.json", `[]`, `[{"files": "internal/notes/web/*.js", "sources": ["internal/notes/sync.go"], "pins": ["go.mod"], "records": ["internal/notes/web/app.js", "internal/notes/sync.go"], "stands_for": ["notebook.notes"]}]`},
			want:   []string{`docs/scoreboard/generated.json: internal/notes/web/*.js: "records" has internal/notes/sync.go, which is not one of these files`},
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

// TestCheckNeedsItsFiles checks that a list that is gone is not taken for an
// empty one.
func TestCheckNeedsItsFiles(t *testing.T) {
	for _, name := range []string{unscored, "docs/scoreboard/generated.json"} {
		files := fixtureFiles()
		delete(files, name)
		if _, err := inspect(treeOf(files)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s: error = %v", name, err)
		}
	}
}

// TestNodeCases covers what makes a title a case that runs.
func TestNodeCases(t *testing.T) {
	const noCase, skips = "has no case", "uses skip, todo or only"
	for source, want := range map[string]string{
		"test('opens a note', () => {});":                                                                                                  "",
		"test(\"opens a note\", async () => {});":                                                                                          "",
		"it(`opens a note`, function () {});":                                                                                              "",
		"await test('opens a note', async (t) => {});":                                                                                     "",
		"test('opens a note', t => {});":                                                                                                   "",
		"test(\n  'opens a note',\n  () => {},\n);":                                                                                        "",
		"test('opens a note', { timeout: 60_000 }, () => {});":                                                                             "",
		"for (const a of [1, 2]) test('opens a note', () => {});":                                                                          "",
		"  test('opens a note', () => {}); // in a loop":                                                                                   "",
		"const items = [{ type: 'todo', text: 'x' }];\ntest('opens a note', () => {});":                                                    "",
		"const open = list.todo === 1;\ntest('opens a note', () => {});":                                                                   "",
		"// was: test('opens a note', () => {});":                                                                                          noCase,
		"// test('opens a note', () => {});":                                                                                               noCase,
		"const saved = `\ntest('opens a note', () => {});\n`;":                                                                             noCase,
		"const saved = `\ntest.skip('another', () => {});\n`;\ntest(`opens a note`, () => {});":                                            skips,
		"const saved = `\nto describe a\nsuite`;\ntest(`opens a note`, () => {});":                                                         skips,
		"const done = `${describe('notes', options, body)}`;\nfunction body() {\n  test('opens a note', () => {});\n}":                     skips,
		"if (a) /`/.test(a);\ntest.skip('another', () => {});\nconst saved = `\n`;\ntest('opens a note', () => {});":                       skips,
		"const half = n++ / 2, a = 'x/', b = ' /* ';\ntest.skip('another', () => {});\nconst c = ' */ ';\ntest('opens a note', () => {});": skips,
		"const half = (n) / 2, a = 'x/', b = ' /* ';\ntest.skip('another', () => {});\nconst c = ' */ ';\ntest('opens a note', () => {});": skips,
		"const half = n / 2, a = 'x/', b = ' /* ';\ntest.skip('another', () => {});\nconst c = ' */ ';\ntest('opens a note', () => {});":   skips,
		"f(/\\/*/);\ntest.skip('another', () => {});\nconst all = 'lib/**/*.js';\ntest('opens a note', () => {});":                         skips,
		"const stars = /[/*]x/;\ntest.skip('another', () => {});\nconst all = '*/';\ntest('opens a note', () => {});":                      skips,
		"suite('notes', { skip: true }, () => {\n  test('opens a note', () => {});\n});":                                                   skips,
		"const example = 'describe()';\ntest('can describe( a thing', () => {});\ntest('opens a note', () => {});":                         "",
		"const pattern = /describe/;\ntest('opens a note', () => {});":                                                                     "",
		"if (a) /describe/.test(a);\ntest('opens a note', () => {});":                                                                      "",
		"/describe/.test(a);\ntest('opens a note', () => {});":                                                                             "",
		"const x = fn() / /describe/.test(a);\ntest('opens a note', () => {});":                                                            "",
		"const words = s.split(/ /); test.skip('another', () => {}); const half = n / 2;\ntest('opens a note', () => {});":                 skips,
		"const kind = typeof /\\/*/;\ntest.skip('another', () => {});\nconst all = 'lib/**/*.js';\ntest('opens a note', () => {});":        skips,
		"const quote = typeof /'/; describe('notes', options(), () => {\n  test('opens a note', () => {});\n});":                           skips,
		"const path = /\\/ test.skip/;\ntest('opens a note', () => {});":                                                                   "",
		"const text = 'it\\'s // here'; test.skip('another', () => {});\ntest('opens a note', () => {});":                                  skips,
		"const re = /describe/// comment\ntest('opens a note', () => {});":                                                                 "",
		"if (a) {}\n/describe/.test(a);\ntest('opens a note', () => {});":                                                                  "",
		"const x = `${ /test.skip/ }`;\ntest('opens a note', () => {});":                                                                   "",
		"const x = {} / test.skip / 2;\ntest('opens a note', () => {});":                                                                   skips,
		"des /x/ cribe('notes', () => {});\ntest('opens a note', () => {});":                                                               "",
		"const x = `${describe}`;\ntest('opens a note', () => {});":                                                                        skips,
		"import { suite, test, describe } from 'node:test';\ndescribe('notes', () => {\n  test('opens a note', () => {});\n});":            "",
		"import { describe as d, test } from 'node:test';\nd('notes', { skip: true }, () => {\n  test('opens a note', () => {});\n});":     skips,
		"const { suite: s, test } = require('node:test');\ns('notes', options, () => {\n  test('opens a note', () => {});\n});":            skips,
		"const group = describe;\ngroup('notes', options, () => {\n  test('opens a note', () => {});\n});":                                 skips,
		"/*\ntest('opens a note', () => {});\n*/":                                                                                          noCase,
		"const title = 'opens a note';":                                                                                                    noCase,
		"test('opens a note');":                                                                                                            noCase,
		"test('opens a note', opts, () => {});":                                                                                            noCase,
		"test('opens a note', { ...opts }, () => {});":                                                                                     noCase,
		"if (canvas) test('opens a note', () => {});":                                                                                      noCase,
		"canvas && test('opens a note', () => {});":                                                                                        noCase,
		"test('opens a note', { skip: true }, () => {});":                                                                                  skips,
		"test('opens a note', { 'skip': true }, () => {});":                                                                                skips,
		"test('opens a note', { ['skip']: true }, () => {});":                                                                              skips,
		"const skip = !canvas;\ntest('opens a note', { skip }, () => {});":                                                                 skips,
		"block.todo = true;\nbyKind['todo'] = 2;\ntest('opens a note', () => {});":                                                         "",
		"const names = { text: 'Text', todo: 'To-do' };\ntest('opens a note', () => {});":                                                  "",
		"rows.skip(10);\nread({ skip: 10, limit: 5 });\ntest('opens a note', () => {});":                                                   "",
		"// test.skip hides a case\ntest('opens a note', () => {});":                                                                       "",
		"const all = 'src/*.js';\ntest('opens a note', () => {});\nread('**/lib');":                                                        "",
		"describe('notes', { timeout: 5 }, () => {\n  test('opens a note', () => {});\n});":                                                "",
		"test('opens a note', { [word]: true }, () => {});":                                                                                noCase,
		"const it = canvas ? test : test.skip;\nit('opens a note', () => {});":                                                             skips,
		"const it = test.todo.bind(test);\nit('opens a note', () => {});":                                                                  skips,
		"import { skip as test } from 'node:test';\ntest('opens a note', () => {});":                                                       skips,
		"const { skip: test } = require('node:test');\ntest('opens a note', () => {});":                                                    skips,
		"describe('notes', { skip: true }, () => {\n  test('opens a note', () => {});\n});":                                                skips,
		"describe('notes', options, () => {\n  test('opens a note', () => {});\n});":                                                       skips,
		"describe('notes', { ...options }, () => {\n  test('opens a note', () => {});\n});":                                                skips,
		"test('opens a note', (t) => { t.skip('no canvas'); });":                                                                           skips,
		"test('opens a note', (t) => { t['skip'](); });":                                                                                   skips,
		"test('opens a note', (t) => { t?.skip(); });":                                                                                     skips,
		"test('opens a note', (t) => { t?.['skip'](); });":                                                                                 skips,
		"test('opens a note', (t) => { t.skipped = 0; });":                                                                                 "",
		"test('it only opens', () => {});\ntest('opens a note', () => {});":                                                                "",
		"describe('notes', options(), () => {\n  test('opens a note', () => {});\n});":                                                     skips,
		"describe('notes', canvas ? {} : { skip: true }, () => {\n  test('opens a note', () => {});\n});":                                  skips,
		"describe('notes', (options), () => {\n  test('opens a note', () => {});\n});":                                                     skips,
		"describe(name, () => {\n  test('opens a note', () => {});\n});":                                                                   skips,
		"suite('notes', options, () => {\n  test('opens a note', () => {});\n});":                                                          skips,
		"suite('notes', () => {\n  test('opens a note', () => {});\n});":                                                                   "",
		"describe('notes', async function () {\n  test('opens a note', () => {});\n});":                                                    "",
		"const dir = /^src\\/*/;\ntest.skip('another', () => {});\nconst all = 'lib/**/*.js';\ntest('opens a note', () => {});":            skips,
		"const url = /^https?:[/*]\\//; test.skip('another', () => {});\ntest('opens a note', () => {});":                                  skips,
		"f(a => /'/.test(a), b / 2); // it's here\ntest('opens a note', () => {});":                                                        "",
		"if (/* test.skip */ x) y = (a / b) / c; // test.skip\ntest('opens a note', () => {});":                                            "",
		"function f() { return /\\/*/; }\ntest.skip('another', () => {});\ntest('opens a note', () => {}); // */":                          skips,
		"test.only('another', () => {});\ntest('opens a note', () => {});":                                                                 skips,
		"const s = `\\${`;\ntest('opens a note', () => {});":                                                                               "",
		"const s = `$${a}$`;\ntest('opens a note', () => {});":                                                                             "",
		"const s = `${f({ a: 1 }, '`')}`;\ntest('opens a note', () => {});":                                                                "",
		"const s = `${a ? \"{\" : `{${b}`}`;\ntest('opens a note', () => {});":                                                             "",
		"const s = `${a /* { */ + 1}`;\ntest('opens a note', () => {});":                                                                   "",
		"const s = `${a.replace(/{/, '')}`;\ntest('opens a note', () => {});":                                                              "",
		"const s = `${f({ a: b / 2 }) / 4}`;\ntest('opens a note', () => {});":                                                             "",
		"const s = `${f('{', test.skip)}`;\ntest('opens a note', () => {});":                                                               skips,
		"const re = /[/]'/g; // it's here\ntest('opens a note', () => {});":                                                                "",
		"const { only } = test;\nonly('another', () => {});\ntest('opens a note', f());":                                                   skips,
	} {
		files := fixtureFiles()
		files["internal/notes/web/testdata/app.test.mjs"] = source + "\n"
		got := strings.Join(rowFindings(t, files), "\n")
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s\nfindings %q, want %q", source, got, want)
		}
	}
}

func TestRegexStart(t *testing.T) {
	for want, sources := range map[bool][]string{
		true: {
			"", " \n", "f(", "[", "{", "f(a,", "a;", "a ? b :", "!", "a &", "a |", "a ?", "a *", "a /", "a %", "a ^", "~", "a <", "a >",
			"a =", "() =>", "a +", "a -", "+", "-", "[...", "[...typeof", "await", "case", "export default", "delete", "do", "else", "a in",
			"a of", "return", "throw", "typeof", "void", "yield",
			"if (a)", "while (f(a))", "for (;;) ", "with\n(a)", "}", "{}", "if (a) { b = {}; }", "a; {}", "{ {}", "{} {}", "case 1: {}", "else {}",
		},
		false: {
			"a", "1", "$", "_", "A", "a++", "a--", "''", "a[0]", "1.", ")", "(a)", "f(a)", "f(if (a))", "a.in", "a?.of", "a.default",
			"f({}", "[{}", "f(a, {}", "a = {}", "a = { b: {} }", "a ? {}", "a + {}", "a - {}", "a * {}", "a / {}", "a % {}", "!{}", "a & {}",
			"a | {}", "a ^ {}", "~{}", "a < {}", "await {}", "case {}", "a in {}", "a of {}", "return {}", "throw {}", "yield {}",
		},
	} {
		for _, src := range sources {
			if got := jsRegexStart([]byte(src), len(src)); got != want {
				t.Errorf("a slash after %q starts a regular expression: %v, want %v", src, got, want)
			}
		}
	}
}

func TestStrip(t *testing.T) {
	for src, want := range map[string]string{
		"a/* b */in c // d\ne":    "a in c  \ne",
		"a = /x/ / 2 / b":         "a =   / 2 / b",
		"if (f(')')) /x/.test(b)": "if (f(')'))  .test(b)",
		"a = /x\ny / b":           "a = /x\ny / b",
		"a = /x":                  "a = /x",
		"a = `b${/x/}c${d}`":      "a = `b   c d `",
	} {
		if got := strip(src, func(string) bool { return false }, true); got != want {
			t.Errorf("%q is read as %q, want %q", src, got, want)
		}
	}
}

func TestList(t *testing.T) {
	files := fixtureFiles()
	files["internal/notes/native.go"] = "package notes\n\nimport \"C\"\n" // the releases are built without cgo
	files["internal/notes/tagged.go"] = "//go:build cgo\n\npackage notes\n"
	files["internal/notes/open_windows.go"] = "package notes\n"
	files["internal/notes/open_plan9.go"] = "package notes\n"
	c, err := inspect(treeOf(files))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"criterion\tdocs/spec/notes.md\tSpeed\t15",
		"file\tcmd/flats/main.go",
		"file\tinternal/notes/notes.go",
		"file\tinternal/notes/open_windows.go",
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
