package scoreboard

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// recordedRuns are the real results of two runs of evidenceTests, by artifact.
var (
	recordedOnce sync.Once
	recordedRuns map[string]string
)

func recordRuns(t *testing.T) map[string]string {
	t.Helper()
	recordedOnce.Do(func() {
		module := t.TempDir()
		writeFiles(t, module, map[string]string{
			"go.mod":                       "module example.test/app\n\ngo 1.27\n",
			"internal/notes/notes_test.go": evidenceTests,
		})
		runs := map[string]string{}
		for artifact, args := range map[string][]string{
			"scoreboard.test.other/go.jsonl": {"./..."},
			"scoreboard.windows/go.jsonl":    {"-short", "-run", "Elsewhere|Broken", "./..."},
		} {
			var results bytes.Buffer
			if err := Record(bytes.NewReader(goTestJSON(t, module, args...)), &bytes.Buffer{}, &results, false); err != nil {
				t.Fatal(err)
			}
			runs[artifact] = results.String()
		}
		recordedRuns = runs
	})
	if recordedRuns == nil {
		t.Fatal("the test runs could not be recorded")
	}
	return recordedRuns
}

const (
	allJobs = `{"changes": {"result": "success"}, "docs-web": {"result": "success"}, "test": {"result": "success"}, "netbird": {"result": "success"},
"sheet-browser": {"result": "success"}, "windows": {"result": "success"}, "install-macos": {"result": "success"}, "container": {"result": "success"}, "notebook-memory": {"result": "skipped"}}`

	// Each test has one outcome on Linux and another with -short, which stands
	// for a second job.
	evidenceTests = `package notes

import "testing"

func TestNotes(t *testing.T) {}
func TestWeb(t *testing.T)   {}
func TestPart(t *testing.T) {
	t.Run("runs", func(t *testing.T) {})
	t.Run("white space", func(t *testing.T) {})
	t.Run("may skip", func(t *testing.T) { t.Skip("no browser") })
	t.Run("bell\a", func(t *testing.T) {})
}
func TestElsewhere(t *testing.T) {
	if !testing.Short() {
		t.Skip("only in the second job")
	}
}
func TestNever(t *testing.T) { t.Skip("needs a device") }
func TestBroken(t *testing.T) {
	if testing.Short() {
		t.Fatal("broken in the second job")
	}
}
`
	smokeScript = `#!/bin/sh
echo "== fresh install"
echo "installed"
[ -n "${SKIP_STEP:-}" ] || echo "== uninstall"
echo "install-smoke: ok"
`
)

// evidenceFixture is a repository with a module that runs, and the recorded
// results of three jobs.
func evidenceFixture(t *testing.T, check string, scriptEnv ...string) (files map[string]string, dir string) {
	t.Helper()
	files = fixtureFiles()
	files["internal/notes/notes_test.go"] = evidenceTests
	files["scripts/install-smoke.sh"] = smokeScript
	files[".github/workflows/ci.yml"] = "jobs:\n  test:\n  netbird:\n  sheet-browser:\n  windows:\n  notebook-memory:\n  docs-web:\n  container:\n    run: scripts/install-smoke.sh dist\n"
	edit(t, files, notesRow, `{"go": "./internal/notes", "tests": ["TestNotes"]}`, check)
	dir = t.TempDir()
	writeFiles(t, dir, recordRuns(t))

	smoke := exec.Command("sh", "-c", smokeScript)
	smoke.Env = append(os.Environ(), scriptEnv...)
	out, err := smoke.Output()
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{
		"scoreboard.container/install-smoke.sh.log": string(out),
		"jobs.json": allJobs,
	})
	return files, dir
}

func evidenceFindings(t *testing.T, files map[string]string, lanes, dir string) []string {
	t.Helper()
	found, err := Evidence(treeOf(files), dir, lanes)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range found {
		if f.Rule != "25.3" {
			t.Errorf("finding of rule %s: %s", f.Rule, f)
		}
		out = append(out, f.String())
	}
	return out
}

func TestEvidence(t *testing.T) {
	const at = "docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: "
	const fix = `. Make a CI job run it, name another check, or say what is "missing"`
	goCheck := func(tests, more string) string {
		return `{"go": "./internal/notes", "tests": ["` + tests + `"]` + more + `}`
	}
	for name, c := range map[string]struct {
		check string
		env   string
		lanes string
		want  string
	}{
		"passes":                        {check: goCheck("TestNotes", "")},
		"a subtest":                     {check: goCheck("TestPart/runs", "")},
		"a spaced subtest":              {check: goCheck("TestPart/white space", "")},
		"a subtest that rings":          {check: goCheck(`TestPart/bell\u0007`, "")},
		"an unlisted skip":              {check: goCheck("TestPart", ""), want: at + "TestPart of ./internal/notes skipped TestPart/may_skip in test.other" + fix + `, or list the subtest under "skips" with a reason`},
		"a listed skip":                 {check: goCheck("TestPart", `, "skips": {"TestPart/may_skip": "The browser suite covers it."}`)},
		"a spaced listed skip":          {check: goCheck("TestPart", `, "skips": {"TestPart/may skip": "The browser suite covers it."}`)},
		"skipped here, passed there":    {check: goCheck("TestElsewhere", "")},
		"named job passed":              {check: goCheck("TestElsewhere", `, "job": "windows"`)},
		"named job skipped":             {check: goCheck("TestElsewhere", `, "job": "test"`), want: at + "TestElsewhere of ./internal/notes was skipped in test.other" + fix},
		"skipped everywhere":            {check: goCheck("TestNever", ""), want: at + "TestNever of ./internal/notes was skipped in test.other" + fix},
		"failed in one job":             {check: goCheck("TestBroken", ""), want: at + "TestBroken of ./internal/notes failed in windows"},
		"failed in a job not named":     {check: goCheck("TestBroken", `, "job": "test"`)},
		"never ran":                     {check: goCheck("TestNotes/gone", ""), want: at + "TestNotes/gone of ./internal/notes did not run in any job" + fix},
		"never ran in the named job":    {check: goCheck("TestNotes", `, "job": "windows"`), want: at + "TestNotes of ./internal/notes did not run in the job windows" + fix},
		"only on main, in a pull":       {check: goCheck("TestNotes", `, "job": "notebook-memory"`), lanes: "pr"},
		"only on main, on main":         {check: goCheck("TestNotes", `, "job": "notebook-memory"`), lanes: "main", want: at + "TestNotes of ./internal/notes did not run in the job notebook-memory" + fix},
		"Node through Go":               {check: `{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestWeb"}}`},
		"Node through a skipped test":   {check: `{"node": "internal/notes/web/testdata/app.test.mjs", "tests": ["opens a note"], "via": {"go": "./internal/notes", "test": "TestNever"}}`, want: at + "TestNever of ./internal/notes was skipped in test.other" + fix},
		"Node through its job":          {check: `{"node": "internal/apps/docs/_web/src/edit.test.js", "tests": ["types a letter"], "via": {"job": "docs-web"}}`},
		"script":                        {check: `{"script": "scripts/install-smoke.sh", "prints": ["== uninstall", "install-smoke: ok"], "job": "container"}`},
		"script that left out a step":   {check: `{"script": "scripts/install-smoke.sh", "prints": ["== uninstall", "install-smoke: ok"], "job": "container"}`, env: "SKIP_STEP=1", want: at + `scripts/install-smoke.sh did not print "== uninstall" in the job container` + fix},
		"script lines in another order": {check: `{"script": "scripts/install-smoke.sh", "prints": ["install-smoke: ok", "== uninstall"], "job": "container"}`, want: at + `scripts/install-smoke.sh did not print "== uninstall" after "install-smoke: ok" in the job container` + fix},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var env []string
			if c.env != "" {
				env = []string{c.env}
			}
			files, dir := evidenceFixture(t, c.check, env...)
			lanes := c.lanes
			if lanes == "" {
				lanes = "pr"
			}
			if lanes == "main" {
				writeFiles(t, dir, map[string]string{"jobs.json": strings.ReplaceAll(allJobs, "skipped", "success")})
			}
			if got := strings.Join(evidenceFindings(t, files, lanes, dir), "\n"); got != c.want {
				t.Errorf("findings:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

// TestEvidenceOfRepeatedAndUnfinishedTests adds the results of a lane by hand,
// because go test gives them only when something is badly broken.
func TestEvidenceOfRepeatedAndUnfinishedTests(t *testing.T) {
	const pass = `{"package":"example.test/app/internal/notes","test":"TestNotes","result":"pass"}` + "\n"
	fail, never := strings.Replace(pass, `"pass"`, `"fail"`, 1), strings.Replace(pass, `"pass"`, `"unfinished"`, 1)
	const broke = "docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: TestNotes of ./internal/notes failed in netbird\n" +
		"docs/scoreboard/features/platform.json: platform.store/keeps-text: TestNotes of ./internal/notes failed in netbird"
	files, dir := evidenceFixture(t, `{"go": "./internal/notes", "tests": ["TestNotes"]}`)
	for name, c := range map[string]struct{ results, want string }{
		"passed twice":            {pass + pass, ""},
		"failed, then passed":     {fail + pass, broke},
		"passed, then failed":     {pass + fail, broke},
		"never finished":          {never, broke},
		"passed, never finished":  {pass + never, broke},
		"no results in this lane": {"", ""},
	} {
		writeFiles(t, dir, map[string]string{"scoreboard.netbird/go.jsonl": c.results})
		if got := strings.Join(evidenceFindings(t, files, "pr", dir), "\n"); got != c.want {
			t.Errorf("%s: findings:\n%s\nwant:\n%s", name, got, c.want)
		}
	}
}

// TestEvidenceOfSkippedSubtests checks which skipped tests are part of the
// named one, and that one job without the skip is enough.
func TestEvidenceOfSkippedSubtests(t *testing.T) {
	const pass = `{"package":"example.test/app/internal/notes","test":"TestNotes","result":"pass"}` + "\n"
	skip := func(pkg, test string) string {
		return `{"package":"example.test/app/` + pkg + `","test":"` + test + `","result":"skip"}` + "\n"
	}
	for name, c := range map[string]struct {
		job, results string
		bad          bool
	}{
		"a subtest":                        {`, "job": "netbird"`, pass + skip("internal/notes", "TestNotes/in"), true},
		"a subtest, but not in every job":  {"", pass + skip("internal/notes", "TestNotes/in"), false},
		"a test whose name begins alike":   {`, "job": "netbird"`, pass + skip("internal/notes", "TestNotesLater"), false},
		"a subtest of the same name apart": {`, "job": "netbird"`, pass + skip("internal/other", "TestNotes/in"), false},
	} {
		files, dir := evidenceFixture(t, `{"go": "./internal/notes", "tests": ["TestNotes"]`+c.job+`}`)
		writeFiles(t, dir, map[string]string{"scoreboard.netbird/go.jsonl": c.results})
		if got := evidenceFindings(t, files, "pr", dir); (len(got) > 0) != c.bad {
			t.Errorf("%s: findings: %q", name, got)
		}
	}
}

// TestEvidenceOfASyntaxCheck covers a job that names the script but only
// checks its syntax: nothing is recorded.
func TestEvidenceOfASyntaxCheck(t *testing.T) {
	files, dir := evidenceFixture(t, `{"script": "scripts/install-smoke.sh", "prints": ["== uninstall"], "job": "netbird"}`)
	files[".github/workflows/ci.yml"] = "jobs:\n  test:\n  docs-web:\n  netbird:\n    run: sh -n scripts/install-smoke.sh\n"
	want := `docs/scoreboard/features/notebook.json: notebook.notes/opens-at-once: scripts/install-smoke.sh did not run in the job netbird. Make a CI job run it, name another check, or say what is "missing"`
	if got := strings.Join(evidenceFindings(t, files, "pr", dir), "\n"); got != want {
		t.Errorf("findings:\n%s\nwant:\n%s", got, want)
	}
}

func TestEvidenceOfFailedJobs(t *testing.T) {
	files, dir := evidenceFixture(t, `{"go": "./internal/notes", "tests": ["TestNotes"]}`)
	for name, c := range map[string]struct {
		jobs, lanes, want string
	}{
		"all succeeded":                    {allJobs, "pr", ""},
		"changes does not matter":          {strings.Replace(allJobs, `"changes": {"result": "success"}`, `"changes": {"result": "failure"}`, 1), "pr", ""},
		"a failed job":                     {strings.Replace(allJobs, `"windows": {"result": "success"}`, `"windows": {"result": "failure"}`, 1), "pr", ".github/workflows/ci.yml: the job windows ended with failure, so its checks do not count"},
		"a skipped job":                    {strings.Replace(allJobs, `"container": {"result": "success"}`, `"container": {"result": "skipped"}`, 1), "pr", ".github/workflows/ci.yml: the job container ended with skipped, so its checks do not count"},
		"the memory tests skipped on main": {allJobs, "main", ".github/workflows/ci.yml: the job notebook-memory ended with skipped, so its checks do not count"},
		"a job that is not needed":         {strings.Replace(allJobs, `"netbird": {"result": "success"},`, "", 1), "pr", ".github/workflows/ci.yml: the job netbird has no result; scoreboard-evidence has to need it"},
	} {
		writeFiles(t, dir, map[string]string{"jobs.json": c.jobs})
		if got := strings.Join(evidenceFindings(t, files, c.lanes, dir), "\n"); got != c.want {
			t.Errorf("%s: findings:\n%s\nwant:\n%s", name, got, c.want)
		}
	}
	for _, job := range []string{"container", "docs-web", "install-macos", "netbird", "notebook-memory", "sheet-browser", "test", "windows"} {
		jobs := regexp.MustCompile(`"`+job+`": \{"result": "\w+"\}`).ReplaceAllString(allJobs, `"`+job+`": {"result": "failure"}`)
		writeFiles(t, dir, map[string]string{"jobs.json": jobs})
		want := ".github/workflows/ci.yml: the job " + job + " ended with failure, so its checks do not count"
		if got := strings.Join(evidenceFindings(t, files, "pr", dir), "\n"); got != want {
			t.Errorf("%s failed: findings:\n%s\nwant:\n%s", job, got, want)
		}
	}
}

// TestEvidenceNeedsReadableRows checks that broken rows are not judged as if
// they had no checks.
func TestEvidenceNeedsReadableRows(t *testing.T) {
	files, dir := evidenceFixture(t, `{"go": "./internal/notes", "tests": ["TestNotes"]}`)
	edit(t, files, storeRow, `"links": []`, `"links": [], "score": 1`)
	if _, err := Evidence(treeOf(files), dir, "pr"); err == nil || !strings.Contains(err.Error(), `unknown field "score"`) {
		t.Errorf("error = %v", err)
	}
}
