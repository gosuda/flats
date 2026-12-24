package scoreboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// memoryJob runs on main only (docs/spec/feature-scoreboard.md, rule 10).
const memoryJob = "notebook-memory"

// evidenceJobs are the jobs whose results count.
var evidenceJobs = []string{"container", "docs-web", "install-macos", "netbird", memoryJob, "sheet-browser", "test", "windows"}

// artifactPrefix starts the name of an artifact: scoreboard.<job>.<lane>, or
// scoreboard.<job> for a job without lanes.
const artifactPrefix = "scoreboard."

// lane is what one lane of a job recorded.
type lane struct {
	job  string
	name string // job and lane
	// runs holds the results of each go test, by import path and test. A test
	// that ran twice in one run keeps the worse result.
	runs    []map[[2]string]string
	scripts map[string][]string // output lines by base name of the script
}

// Evidence judges the checks of all rows by what CI recorded in dir (25.3).
// lanes is "pr" or "main".
func Evidence(t *Tree, dir, lanes string) ([]Finding, error) {
	board, findings, err := load(t)
	if err != nil {
		return nil, err
	}
	if len(findings) > 0 {
		return nil, fmt.Errorf("the rows cannot be read: %s", findings[0])
	}
	e := &evidence{tree: t, onMain: lanes == "main"}
	if err := e.read(dir); err != nil {
		return nil, err
	}
	for _, f := range board.Features {
		for i := range f.Requirements {
			r := &f.Requirements[i]
			for _, k := range r.Checks {
				problems, err := e.judge(k)
				if err != nil {
					return nil, err
				}
				for _, p := range problems {
					e.findings = append(e.findings, Finding{Rule: ruleChecks, File: f.file(), Feature: f.ID, Item: r.ID, Message: p})
				}
			}
		}
	}
	sortFindings(e.findings)
	return e.findings, nil
}

type evidence struct {
	tree     *Tree
	onMain   bool
	lanes    []lane
	findings []Finding
}

func (e *evidence) read(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "jobs.json"))
	if err != nil {
		return err
	}
	var jobs map[string]struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(b, &jobs); err != nil {
		return fmt.Errorf("jobs.json: %w", err)
	}
	for _, name := range evidenceJobs {
		message := ""
		switch result := jobs[name].Result; {
		case result == "":
			message = fmt.Sprintf("the job %s has no result; scoreboard-evidence has to need it", name)
		case result != "success" && !(result == "skipped" && name == memoryJob && !e.onMain):
			message = fmt.Sprintf("the job %s ended with %s, so its checks do not count", name, result)
		}
		if message != "" {
			e.findings = append(e.findings, Finding{Rule: ruleChecks, File: ciFile, Message: message})
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, d := range entries {
		name, ok := strings.CutPrefix(d.Name(), artifactPrefix)
		if !ok || !d.IsDir() {
			continue
		}
		l := lane{name: name, scripts: map[string][]string{}}
		l.job, _, _ = strings.Cut(name, ".")
		if err := l.read(filepath.Join(dir, d.Name())); err != nil {
			return err
		}
		e.lanes = append(e.lanes, l)
	}
	return nil
}

func (l *lane) read(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, d := range entries {
		b, err := os.ReadFile(filepath.Join(dir, d.Name()))
		if err != nil {
			return err
		}
		if script, ok := strings.CutSuffix(d.Name(), ".log"); ok {
			for line := range strings.Lines(string(b)) {
				l.scripts[script] = append(l.scripts[script], strings.TrimSpace(line))
			}
			continue
		}
		run := map[[2]string]string{}
		for results := json.NewDecoder(bytes.NewReader(b)); ; {
			var r testResult
			err := results.Decode(&r)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return fmt.Errorf("%s: %w", filepath.Join(dir, d.Name()), err)
			}
			k := [2]string{r.Package, r.Test}
			if slices.Index(worst, r.Result) < slices.Index(worst, run[k]) || run[k] == "" {
				run[k] = r.Result
			}
		}
		l.runs = append(l.runs, run)
	}
	return nil
}

// worst orders the results of a test.
var worst = []string{failed, unfinished, skipped, passed}

// goTestOutputName applies the rewriting the testing package applies to each
// subtest name before it appears in test output. Rows use the names written in
// source, while recorded results use their printable whitespace-free form.
func goTestOutputName(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		var b strings.Builder
		for _, r := range part {
			switch {
			case unicode.IsSpace(r):
				b.WriteByte('_')
			case !strconv.IsPrint(r):
				quoted := strconv.QuoteRune(r)
				b.WriteString(quoted[1 : len(quoted)-1])
			default:
				b.WriteRune(r)
			}
		}
		parts[i] = b.String()
	}
	return strings.Join(parts, "/")
}

// howToFix ends a message about a check that CI did not see pass.
const howToFix = `. Make a CI job run it, name another check, or say what is "missing"`

// judge says why a check does not count.
func (e *evidence) judge(k Check) ([]string, error) {
	if k.Job == memoryJob && !e.onMain {
		return nil, nil
	}
	switch {
	case k.Go != "":
		return e.judgeTests(k.Go, k.Tests, k.Skips, k.Job)
	case k.Node != "" && k.Via != nil && k.Via.Go != "":
		return e.judgeTests(k.Via.Go, []string{k.Via.Test}, nil, "")
	case k.Script != "":
		return e.judgeScript(k), nil
	}
	return nil, nil // the result of docs-web is among the jobs
}

func (e *evidence) judgeTests(pkg string, tests []string, skips map[string]string, job string) ([]string, error) {
	name, err := importPath(e.tree, path.Clean(pkg))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, test := range tests {
		if p := e.judgeTest(name, test, skips, job); p != "" {
			out = append(out, fmt.Sprintf("%s of %s %s", test, pkg, p))
		}
	}
	return out, nil
}

// judgeTest looks for one run in which the test and its subtests passed
// without a skip that the check does not list, and for a failure in any.
func (e *evidence) judgeTest(pkg, test string, skips map[string]string, job string) string {
	test = goTestOutputName(test)
	if len(skips) > 0 {
		rewritten := make(map[string]string, len(skips))
		for name, reason := range skips {
			rewritten[goTestOutputName(name)] = reason
		}
		skips = rewritten
	}
	clean := false
	var broke, skippedIn, partly []string
	for _, l := range e.lanes {
		if job != "" && l.job != job {
			continue
		}
		for _, run := range l.runs {
			result := run[[2]string{pkg, test}]
			if result == "" {
				continue
			}
			bad, skippedTests := subtests(run, pkg, test, skips)
			switch {
			case bad || result == failed || result == unfinished:
				broke = append(broke, l.name)
			case result == skipped:
				skippedIn = append(skippedIn, l.name)
			case len(skippedTests) > 0:
				partly = append(partly, strings.Join(skippedTests, ", ")+" in "+l.name)
			default:
				clean = true
			}
		}
	}
	switch {
	case len(broke) > 0:
		return "failed in " + strings.Join(broke, ", ")
	case clean:
		return ""
	case len(partly) > 0:
		return "skipped " + strings.Join(partly, "; ") + howToFix + `, or list the subtest under "skips" with a reason`
	case len(skippedIn) > 0:
		return "was skipped in " + strings.Join(skippedIn, ", ") + howToFix
	case job != "":
		return "did not run in the job " + job + howToFix
	}
	return "did not run in any job" + howToFix
}

// subtests looks at the subtests of a test: whether one failed, and which
// were skipped without being listed.
func subtests(run map[[2]string]string, pkg, test string, skips map[string]string) (bad bool, skippedTests []string) {
	for k, result := range run {
		if k[0] != pkg || !strings.HasPrefix(k[1], test+"/") {
			continue
		}
		switch result {
		case failed, unfinished:
			bad = true
		case skipped:
			if _, listed := skips[k[1]]; !listed {
				skippedTests = append(skippedTests, k[1])
			}
		}
	}
	slices.Sort(skippedTests)
	return bad, skippedTests
}

func (e *evidence) judgeScript(k Check) []string {
	where := fmt.Sprintf(" in the job %s", k.Job)
	problem := k.Script + " did not run" + where + howToFix
	for _, l := range e.lanes {
		lines, ok := l.scripts[path.Base(k.Script)]
		if l.job != k.Job || !ok {
			continue
		}
		after := ""
		problem = ""
		for _, want := range k.Prints {
			i := slices.Index(lines, want)
			if i < 0 {
				problem = fmt.Sprintf("%s did not print %q%s%s%s", k.Script, want, after, where, howToFix)
				break
			}
			lines = lines[i+1:]
			after = fmt.Sprintf(" after %q", want)
		}
		if problem == "" {
			return nil
		}
	}
	return []string{problem}
}
